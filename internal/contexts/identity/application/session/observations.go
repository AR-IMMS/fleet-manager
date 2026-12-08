package session

import (
	"context"
	"slices"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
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
	Components             *domain.ComponentInventory
	Healthy                *bool
	RemoteConfigStatus     *string
	RemoteConfigHashHex    string
	RemoteConfigError      string
	EffectiveConfigPresent bool
	EffectiveConfigHashHex string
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
	result := r.ObserveReportContext(ctx, l, report, now)
	return result.Accepted, result.RequestFullState
}

type ObserveResult struct {
	Accepted                   bool
	RequestFullState           bool
	RequestAvailableComponents bool
}

// ObserveReportContext extends the existing session fence with component negotiation.
func (r *Registry) ObserveReportContext(ctx context.Context, l *Lease, report Report, now time.Time) ObserveResult {
	result, observer, event, connObserver, connEvent := r.observeLocked(ctx, l, report, now)
	if result.Accepted && observer != nil && event != nil {
		observer.OnRemoteConfigReported(ctx, *event)
	}
	if result.Accepted && connObserver != nil && connEvent != nil {
		connObserver.OnAgentConnected(ctx, *connEvent)
	}
	return result
}

func (r *Registry) observeLocked(ctx context.Context, l *Lease, report Report, now time.Time) (ObserveResult, port.RemoteConfigObserver, *port.RemoteConfigReport, port.AgentConnectedObserver, *port.AgentConnectedEvent) {
	if l == nil || ctx.Err() != nil {
		return ObserveResult{}, nil, nil, nil, nil
	}
	agentLock := r.agentLock(l.principal.AgentID())
	agentLock.Lock()
	defer agentLock.Unlock()
	r.mu.Lock()
	if _, ok := r.pending[l]; !ok || r.latest[l.principal.AgentID()] != l {
		r.mu.Unlock()
		return ObserveResult{}, nil, nil, nil, nil
	}
	previous := l.observation
	observer := r.remoteObserver
	connObserver := r.connectedObserver
	r.mu.Unlock()
	first := previous.ReceivedAt.IsZero()
	if !first && report.Sequence <= previous.Sequence {
		return ObserveResult{Accepted: true, RequestFullState: true, RequestAvailableComponents: needsComponents(previous)}, nil, nil, nil, nil
	}
	gap := !first && report.Sequence-previous.Sequence != 1
	if gap {
		previous = Observation{}
	}
	if report.Description != nil {
		if previous.Description.ServiceName != report.Description.ServiceName || previous.Description.ServiceVersion != report.Description.ServiceVersion || previous.Description.OS != report.Description.OS || previous.Description.Architecture != report.Description.Architecture {
			previous.Components = domain.ComponentInventory{}
		}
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
	// Zero may mean omitted capabilities on subsequent OpAMP messages.
	if report.Capabilities != 0 {
		previous.AdvertisedCapabilities = report.Capabilities
		previous.CapabilitiesAt = now
	}
	if previous.AdvertisedCapabilities&ReportsAvailableComponents == 0 {
		previous.Components = domain.ComponentInventory{}
	} else if report.Components != nil {
		incoming := *report.Components
		if incoming.Complete && incoming.Hash != "" {
			incoming.Items = slices.Clone(incoming.Items)
			incoming.ReportedAt = now
			previous.Components = incoming
		} else if incoming.Hash == "" || incoming.Hash != previous.Components.Hash || len(incoming.Items) != 0 {
			previous.Components = domain.ComponentInventory{Hash: incoming.Hash}
		}
	}
	previous.Sequence = report.Sequence
	previous.ReceivedAt = now
	if l.generation == ^uint64(0) {
		return ObserveResult{}, nil, nil, nil, nil
	}
	nextGeneration := l.generation + 1
	if r.store != nil {
		key := observationKey{agentID: l.principal.AgentID(), enrollmentID: l.principal.EnrollmentID()}
		var accepted bool
		nextGeneration, accepted = r.enqueueObservation(key, nextGeneration, previous)
		if !accepted {
			return ObserveResult{}, nil, nil, nil, nil
		}
	}
	l.observation = previous
	l.generation = nextGeneration

	var event *port.RemoteConfigReport
	if observer != nil && (report.RemoteConfigStatus != nil || report.EffectiveConfigPresent || report.Healthy != nil) {
		e := port.RemoteConfigReport{
			AgentID:                l.principal.AgentID(),
			EnrollmentID:           l.principal.EnrollmentID(),
			Sequence:               report.Sequence,
			EffectiveConfigPresent: report.EffectiveConfigPresent,
			EffectiveConfigHashHex: report.EffectiveConfigHashHex,
			CurrentHealthy:         previous.Health == "HEALTHY",
			ReportedAt:             now,
		}
		if report.RemoteConfigStatus != nil {
			e.HasRemoteConfigStatus = true
			e.Status = *report.RemoteConfigStatus
			e.ReportedHashHex = report.RemoteConfigHashHex
			e.ErrorMessage = report.RemoteConfigError
		}
		if report.Healthy != nil {
			e.HasHealth = true
			e.CollectorHealthy = *report.Healthy
		}
		event = &e
	}
	var connEvent *port.AgentConnectedEvent
	if connObserver != nil && previous.Components.Complete && !l.componentsReadyNotified {
		l.componentsReadyNotified = true
		connEvent = &port.AgentConnectedEvent{
			AgentID:            l.principal.AgentID(),
			EnrollmentID:       l.principal.EnrollmentID(),
			Sequence:           report.Sequence,
			ComponentsComplete: true,
			ConnectedAt:        now,
		}
	}
	return ObserveResult{Accepted: true, RequestFullState: first || gap, RequestAvailableComponents: needsComponents(previous)}, observer, event, connObserver, connEvent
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
	return l.observation.Clone(), true
}

func needsComponents(o Observation) bool {
	return o.AdvertisedCapabilities&ReportsAvailableComponents != 0 && !o.Components.Complete
}
