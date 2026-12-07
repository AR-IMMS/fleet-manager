// Package session owns process-local authenticated management connection leases.
package session

import (
	"sync"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

const maxTracked = 1024

// Connectivity describes observed management connectivity, not host health.
type Connectivity string

const (
	Unknown Connectivity = "UNKNOWN"
	Online  Connectivity = "ONLINE"
	Offline Connectivity = "OFFLINE"
)

// Snapshot is process-local evidence for the exact enrollment generation.
type Snapshot struct {
	AgentID        domain.AgentID
	EnrollmentID   string
	Status         Connectivity
	ConnectedAt    time.Time
	LastSeenAt     time.Time
	DisconnectedAt time.Time
}

// Lease is an opaque, process-local connection identity. It cannot be reused.
type Lease struct {
	principal   domain.Principal
	serial      uint64
	disconnect  func()
	snapshot    Snapshot
	observation Observation
}

// Registry admits pending connections and selects one authenticated owner per Agent.
// Socket callbacks execute outside its lock; callers still authorize every message.
type Registry struct {
	mu      sync.Mutex
	serial  uint64
	pending map[*Lease]struct{}
	latest  map[domain.AgentID]*Lease
}

// NewRegistry starts with no connectivity evidence, including after restart.
func NewRegistry() *Registry {
	return &Registry{pending: make(map[*Lease]struct{}), latest: make(map[domain.AgentID]*Lease)}
}

// Open registers a socket after handshake authentication, before UID authorization.
// A pending socket is not ONLINE. The disconnect function must be idempotent.
func (r *Registry) Open(p domain.Principal, disconnect func()) *Lease {
	if !p.Valid() || disconnect == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.pending) >= maxTracked {
		return nil
	}
	r.serial++
	l := &Lease{principal: p, serial: r.serial, disconnect: disconnect, snapshot: Snapshot{AgentID: p.AgentID(), EnrollmentID: p.EnrollmentID(), Status: Unknown}}
	r.pending[l] = struct{}{}
	return l
}

// Accept records an already-authorized message, rejecting superseded leases.
// A delayed first report from an older admitted connection cannot steal ownership.
func (r *Registry) Accept(l *Lease, now time.Time) bool {
	r.mu.Lock()
	if _, ok := r.pending[l]; !ok {
		r.mu.Unlock()
		return false
	}
	id := l.principal.AgentID()
	old := r.latest[id]
	if old != nil && old.serial > l.serial {
		r.mu.Unlock()
		return false
	}
	if old == nil && len(r.latest) >= maxTracked {
		// Only discard ended evidence; never evict a live owner to admit another Agent.
		var victim *Lease
		for _, e := range r.latest {
			if e.snapshot.Status == Offline && (victim == nil || e.serial < victim.serial) {
				victim = e
			}
		}
		if victim == nil {
			r.mu.Unlock()
			return false
		}
		delete(r.latest, victim.principal.AgentID())
	}
	// Fence older pending leases as well as the former owner. Otherwise an
	// old first report could be admitted after historical evidence is evicted.
	var closes []func()
	for candidate := range r.pending {
		if candidate.principal.AgentID() == id && candidate.serial < l.serial {
			closes = append(closes, candidate.disconnect)
			r.endLocked(candidate, now)
		}
	}
	if l.snapshot.ConnectedAt.IsZero() {
		l.snapshot.ConnectedAt = now
	}
	l.snapshot.Status = Online
	l.snapshot.LastSeenAt = now
	r.latest[id] = l
	r.mu.Unlock()
	for _, closeConn := range closes {
		closeConn()
	}
	return true
}

// Close ends only the given lease; late close callbacks cannot end a newer owner.
func (r *Registry) Close(l *Lease, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.endLocked(l, now)
}

func (r *Registry) endLocked(l *Lease, now time.Time) {
	if _, ok := r.pending[l]; !ok {
		return
	}
	delete(r.pending, l)
	l.snapshot.Status = Offline
	l.snapshot.DisconnectedAt = now
	l.disconnect = nil
}

// InvalidateEnrollment fences pending and current sockets after durable unlink.
// A retry for an older enrollment cannot invalidate a newly enrolled Agent.
func (r *Registry) InvalidateEnrollment(agentID domain.AgentID, enrollmentID string) {
	r.mu.Lock()
	var closes []func()
	for l := range r.pending {
		if l.principal.AgentID() == agentID && l.principal.EnrollmentID() == enrollmentID {
			closes = append(closes, l.disconnect)
			r.endLocked(l, time.Now().UTC())
		}
	}
	r.mu.Unlock()
	for _, closeConn := range closes {
		closeConn()
	}
}

// Get returns evidence for an exact enrollment. Silence past the caller's
// freshness budget becomes UNKNOWN, not proof of a disconnected socket.
func (r *Registry) Get(agentID domain.AgentID, enrollmentID string, now time.Time, freshness time.Duration) Snapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	l := r.latest[agentID]
	if l == nil || l.principal.EnrollmentID() != enrollmentID {
		return Snapshot{AgentID: agentID, EnrollmentID: enrollmentID, Status: Unknown}
	}
	result := l.snapshot
	if result.Status == Online && (freshness <= 0 || now.Sub(result.LastSeenAt) > freshness) {
		result.Status = Unknown
	}
	return result
}
