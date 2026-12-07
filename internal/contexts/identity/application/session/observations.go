package session

import (
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// Description contains only selected, bounded, reported resource attributes.
// These values are evidence, never proof of Agent identity or Node placement.
type Description struct {
	ServiceName    string
	ServiceVersion string
	Hostname       string
	OS             string
	Architecture   string
}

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

// Observation contains connection-scoped reported facts and per-field receipt
// times. Consumers must evaluate freshness and enrollment independently.
type Observation struct {
	Description            Description
	DescriptionAt          time.Time
	Health                 string
	HealthAt               time.Time
	RemoteConfigStatus     string
	RemoteConfigStatusAt   time.Time
	EffectiveConfigSeenAt  time.Time
	AdvertisedCapabilities uint64
	CapabilitiesAt         time.Time
	Sequence               uint64
	ReceivedAt             time.Time
}

// Observe accepts reports only from the current live owner. A discontinuity
// discards potentially incomplete prior state and requests a full report.
// Duplicate or older messages cannot overwrite observations or refresh them.
func (r *Registry) Observe(l *Lease, report Report, now time.Time) (accepted, requestFullState bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.pending[l]; !ok || r.latest[l.principal.AgentID()] != l {
		return false, false
	}
	previous := l.observation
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
	l.observation = previous
	return true, first || gap
}

// GetObservation returns a value copy for the requested enrollment, including
// last-known data on disconnect. No old-generation data crosses re-enrollment.
// A new connection starts unknown until it sends its own reports.
func (r *Registry) GetObservation(agentID domain.AgentID, enrollmentID string) (Observation, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	l := r.latest[agentID]
	if l == nil || l.principal.EnrollmentID() != enrollmentID || l.observation.ReceivedAt.IsZero() {
		return Observation{}, false
	}
	return l.observation, true
}
