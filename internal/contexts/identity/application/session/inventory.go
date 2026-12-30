package session

import (
	"context"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

const (
	// Pinned Supervisor uses the native 30-second heartbeat. Allow three intervals.
	LivenessBudget  = 90 * time.Second
	HandshakeBudget = 15 * time.Second
	// OpAMP AgentCapabilities bits, as specified on the protocol wire.
	AcceptsRemoteConfig        uint64 = 0x2
	AcceptsRestartCommand      uint64 = 0x400
	ReportsHealth              uint64 = 0x800
	ReportsHeartbeat           uint64 = 0x2000
	ReportsAvailableComponents uint64 = 0x4000
)

// SetObservationStore is composition-time only, before the server starts.
func (r *Registry) SetObservationStore(store port.ObservationStore) { r.store = store }

// Expire closes silent heartbeat-capable owners and incomplete admissions.
// Non-heartbeating clients become UNKNOWN on read, not falsely disconnected.
func (r *Registry) Expire(now time.Time) {
	r.mu.Lock()
	candidates := make([]*Lease, 0, len(r.pending))
	for l := range r.pending {
		candidates = append(candidates, l)
	}
	r.mu.Unlock()
	var closes []func()
	var offlineEvents []ConnectivityChangeEvent
	var connChangeObs func(ConnectivityChangeEvent)
	for _, l := range candidates {
		id := l.principal.AgentID()
		lock := r.agentLock(id)
		lock.Lock()
		r.mu.Lock()
		if _, ok := r.pending[l]; ok {
			expired := l.snapshot.Status == Unknown && now.Sub(l.openedAt) >= HandshakeBudget
			if l.snapshot.Status == Online && l.observation.AdvertisedCapabilities&ReportsHeartbeat != 0 {
				expired = now.Sub(l.snapshot.LastSeenAt) >= LivenessBudget
			}
			if expired {
				wasOnlineOwner := r.latest[id] == l && l.snapshot.Status == Online
				lastSeen := l.snapshot.LastSeenAt
				closes = append(closes, l.disconnect)
				r.endLocked(l, now)
				cur := r.latest[id]
				stillOnline := false
				if cur != nil && cur.snapshot.Status == Online {
					_, stillOnline = r.pending[cur]
				}
				if wasOnlineOwner && !stillOnline && r.connectivityObserver != nil {
					connChangeObs = r.connectivityObserver
					offlineEvents = append(offlineEvents, ConnectivityChangeEvent{
						AgentID:      id,
						EnrollmentID: l.principal.EnrollmentID(),
						Connectivity: Offline,
						LastSeenAt:   lastSeen,
						OccurredAt:   now,
					})
				}
			}
		}
		r.mu.Unlock()
		lock.Unlock()
	}
	for _, closeConn := range closes {
		closeConn()
	}
	if connChangeObs != nil {
		for _, evt := range offlineEvents {
			connChangeObs(evt)
		}
	}
}

// Evidence is a consistent process-local snapshot plus durable last-known facts.
// Live is false for restored evidence, even if the stored timestamp is recent.
type Evidence struct {
	Connectivity Snapshot
	Observation  Observation
	Live         bool
}

func (r *Registry) ReadEvidence(ctx context.Context, id domain.AgentID, enrollment string, now time.Time) (Evidence, error) {
	result, store := r.currentEvidence(id, enrollment, now)
	if !result.Observation.ReceivedAt.IsZero() || store == nil || enrollment == "" {
		return result, nil
	}

	old, _, found, err := store.LoadObservation(ctx, id, enrollment)
	latest, _ := r.currentEvidence(id, enrollment, now)
	if !latest.Observation.ReceivedAt.IsZero() {
		return latest, nil
	}
	if err != nil {
		return Evidence{}, err
	}
	if found {
		latest.Observation = old
		if latest.Connectivity.LastSeenAt.IsZero() {
			latest.Connectivity.LastSeenAt = old.ReceivedAt
		}
	}
	return latest, nil
}

// InventorySnapshot captures live connectivity buckets and sub-24h last-seen
// enrollment IDs under a single registry lock, enforcing LivenessBudget expiry.
func (r *Registry) InventorySnapshot(now, cutoff24h time.Time) port.InventorySummarySessionSnapshot {
	snap := port.InventorySummarySessionSnapshot{
		OnlineEnrollmentIDs:        make([]string, 0),
		OfflineEnrollmentIDs:       make([]string, 0),
		FreshLastSeenEnrollmentIDs: make([]string, 0),
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, l := range r.latest {
		if l == nil {
			continue
		}
		enrollmentID := l.principal.EnrollmentID()
		if enrollmentID == "" {
			continue
		}
		status := l.snapshot.Status
		if status == Online && (l.snapshot.LastSeenAt.IsZero() || now.Sub(l.snapshot.LastSeenAt) >= LivenessBudget) {
			status = Unknown
		}
		switch status {
		case Online:
			snap.OnlineEnrollmentIDs = append(snap.OnlineEnrollmentIDs, enrollmentID)
		case Offline:
			snap.OfflineEnrollmentIDs = append(snap.OfflineEnrollmentIDs, enrollmentID)
		case Unknown:
			// Excluded from online/offline buckets; counted as UNKNOWN connectivity.
		}
		if !l.snapshot.LastSeenAt.IsZero() && !l.snapshot.LastSeenAt.Before(cutoff24h) {
			snap.FreshLastSeenEnrollmentIDs = append(snap.FreshLastSeenEnrollmentIDs, enrollmentID)
		}
	}
	return snap
}

func (r *Registry) currentEvidence(id domain.AgentID, enrollment string, now time.Time) (Evidence, port.ObservationStore) {
	agentLock := r.agentLock(id)
	agentLock.Lock()
	r.mu.Lock()
	result := Evidence{Connectivity: Snapshot{AgentID: id, EnrollmentID: enrollment, Status: Unknown}}
	l := r.latest[id]
	if l != nil && l.principal.EnrollmentID() == enrollment {
		result.Connectivity = l.snapshot
		if result.Connectivity.Status == Online && now.Sub(l.snapshot.LastSeenAt) >= LivenessBudget {
			result.Connectivity.Status = Unknown
		}
		result.Observation = l.observation.Clone()
		result.Live = result.Connectivity.Status == Online && !l.observation.ReceivedAt.IsZero() && now.Sub(l.observation.ReceivedAt) < LivenessBudget
	}
	store := r.store
	r.mu.Unlock()
	agentLock.Unlock()
	return result, store
}
