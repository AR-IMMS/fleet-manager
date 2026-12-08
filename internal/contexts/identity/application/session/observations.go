package session

import (
	"context"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

type Description = domain.Description
type Observation = domain.Observation

// Report is one normalized partial OpAMP report. Nil fields are omitted, not
// explicit clears. No protobuf objects, configuration bodies or errors survive.
type Report struct {
	Sequence               uint64
	Capabilities           uint64
	Description            *Description
	Healthy                *bool
	RemoteConfigStatus     *string
	EffectiveConfigPresent bool
}

// Observe accepts reports only from the current live owner. A discontinuity
// discards potentially incomplete prior state and requests a full report.
// Duplicate or older messages cannot overwrite observations or refresh them.
func (r *Registry) Observe(l *Lease, report Report, now time.Time) (accepted, requestFullState bool) {
	return r.ObserveContext(context.Background(), l, report, now)
}

// ObserveContext accepts a report into process memory after reserving bounded
// asynchronous persistence capacity. A store error does not change the OpAMP
// response; workers retry while the process remains alive.
func (r *Registry) ObserveContext(ctx context.Context, l *Lease, report Report, now time.Time) (accepted, requestFullState bool) {
	if l == nil || ctx.Err() != nil {
		return false, false
	}
	agentLock := r.agentLock(l.principal.AgentID())
	agentLock.Lock()
	defer agentLock.Unlock()
	r.mu.Lock()
	if _, ok := r.pending[l]; !ok || r.latest[l.principal.AgentID()] != l {
		r.mu.Unlock()
		return false, false
	}
	previous := l.observation
	r.mu.Unlock()
	first := previous.ReceivedAt.IsZero()
	if !first && report.Sequence <= previous.Sequence {
		return true, true
	}
	gap := !first && report.Sequence-previous.Sequence != 1
	if gap {
		previous = Observation{}
	}
	if report.Description != nil {
		previous.Description = *report.Description
		previous.DescriptionAt = now
	}
	if report.Healthy != nil {
		previous.Health = "UNHEALTHY"
		if *report.Healthy {
			previous.Health = "HEALTHY"
		}
		previous.HealthAt = now
	}
	if report.RemoteConfigStatus != nil {
		previous.RemoteConfigStatus = *report.RemoteConfigStatus
		previous.RemoteConfigStatusAt = now
	}
	if report.EffectiveConfigPresent {
		previous.EffectiveConfigSeenAt = now
	}
	previous.AdvertisedCapabilities = report.Capabilities
	previous.CapabilitiesAt = now
	previous.Sequence = report.Sequence
	previous.ReceivedAt = now
	if l.generation == ^uint64(0) {
		return false, false
	}
	nextGeneration := l.generation + 1
	if r.store != nil {
		key := observationKey{agentID: l.principal.AgentID(), enrollmentID: l.principal.EnrollmentID()}
		var accepted bool
		nextGeneration, accepted = r.enqueueObservation(key, nextGeneration, previous)
		if !accepted {
			return false, false
		}
	}
	l.observation = previous
	l.generation = nextGeneration
	return true, first || gap
}

// GetObservation returns a value copy for the requested enrollment, including
// last-known data on disconnect. No old-generation data crosses re-enrollment.
// A new connection starts unknown until it sends its own reports.
func (r *Registry) GetObservation(agentID domain.AgentID, enrollmentID string) (Observation, bool) {
	agentLock := r.agentLock(agentID)
	agentLock.Lock()
	defer agentLock.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	l := r.latest[agentID]
	if l == nil || l.principal.EnrollmentID() != enrollmentID || l.observation.ReceivedAt.IsZero() {
		return Observation{}, false
	}
	return l.observation, true
}
