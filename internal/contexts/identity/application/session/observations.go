package session

import (
	"context"
	"maps"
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
	HealthDetail           *domain.ComponentHealthSummary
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

type observeNotifications struct {
	remoteObs     port.RemoteConfigObserver
	remoteEvent   *port.RemoteConfigReport
	connObs       port.AgentConnectedObserver
	connEvent     *port.AgentConnectedEvent
	healthObs     port.HealthObserver
	healthEvent   *port.HealthReportEvent
	hardwareObs   port.HardwareObserver
	hardwareEvent *port.AgentHardwareEvent
}

// ObserveReportContext extends the existing session fence with component negotiation.
func (r *Registry) ObserveReportContext(ctx context.Context, l *Lease, report Report, now time.Time) ObserveResult {
	result, notify := r.observeLocked(ctx, l, report, now)
	if result.Accepted && notify.remoteObs != nil && notify.remoteEvent != nil {
		notify.remoteObs.OnRemoteConfigReported(ctx, *notify.remoteEvent)
	}
	if result.Accepted && notify.connObs != nil && notify.connEvent != nil {
		notify.connObs.OnAgentConnected(ctx, *notify.connEvent)
	}
	if result.Accepted && notify.healthObs != nil && notify.healthEvent != nil {
		notify.healthObs.OnHealthReported(ctx, *notify.healthEvent)
	}
	if result.Accepted && notify.hardwareObs != nil && notify.hardwareEvent != nil {
		notify.hardwareObs.OnAgentHardwareObserved(ctx, *notify.hardwareEvent)
	}
	return result
}

func (r *Registry) observeLocked(ctx context.Context, l *Lease, report Report, now time.Time) (ObserveResult, observeNotifications) {
	if l == nil || ctx.Err() != nil {
		return ObserveResult{}, observeNotifications{}
	}
	agentLock := r.agentLock(l.principal.AgentID())
	agentLock.Lock()
	defer agentLock.Unlock()
	r.mu.Lock()
	if _, ok := r.pending[l]; !ok || r.latest[l.principal.AgentID()] != l {
		r.mu.Unlock()
		return ObserveResult{}, observeNotifications{}
	}
	previous := l.observation
	notify := observeNotifications{
		remoteObs:   r.remoteObserver,
		connObs:     r.connectedObserver,
		healthObs:   r.healthObserver,
		hardwareObs: r.hardwareObserver,
	}
	r.mu.Unlock()
	first := previous.ReceivedAt.IsZero()
	if !first && report.Sequence <= previous.Sequence {
		return ObserveResult{Accepted: true, RequestFullState: true, RequestAvailableComponents: needsComponents(previous)}, observeNotifications{}
	}
	gap := !first && report.Sequence-previous.Sequence != 1
	if gap {
		previous = Observation{}
	}
	descUpdated := false
	hardwareUpdated := false
	if report.Description != nil {
		if previous.Description.ServiceName != report.Description.ServiceName || previous.Description.ServiceVersion != report.Description.ServiceVersion || previous.Description.OS != report.Description.OS || previous.Description.Architecture != report.Description.Architecture {
			previous.Components = domain.ComponentInventory{}
		}
		if previous.Description.OS != report.Description.OS ||
			previous.Description.Env != report.Description.Env ||
			!maps.Equal(previous.Description.HostTags, report.Description.HostTags) ||
			!slices.Equal(previous.Description.ConfiguredEnvKeys, report.Description.ConfiguredEnvKeys) {
			descUpdated = true
		}
		if (first && hasAnyHardwareMetadata(*report.Description)) || hardwareMetadataChanged(previous.Description, *report.Description) {
			hardwareUpdated = true
		}
		clonedDesc := *report.Description
		if clonedDesc.HostTags != nil {
			clonedDesc.HostTags = maps.Clone(clonedDesc.HostTags)
		}
		if clonedDesc.ConfiguredEnvKeys != nil {
			clonedDesc.ConfiguredEnvKeys = slices.Clone(clonedDesc.ConfiguredEnvKeys)
		}
		if clonedDesc.IPAddresses != nil {
			clonedDesc.IPAddresses = slices.Clone(clonedDesc.IPAddresses)
		}
		previous.Description = clonedDesc
		previous.DescriptionAt = now
	}
	if report.Healthy != nil {
		previous.Health = "UNHEALTHY"
		if *report.Healthy {
			previous.Health = "HEALTHY"
		}
		previous.HealthAt = now
	}
	if report.HealthDetail != nil {
		detail := *report.HealthDetail
		detail.Components = slices.Clone(detail.Components)
		previous.HealthDetail = detail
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
	if report.EffectiveConfigPresent && report.EffectiveConfigHashHex != "" {
		previous.EffectiveConfigHashHex = report.EffectiveConfigHashHex
	}
	if report.RemoteConfigHashHex != "" {
		previous.ReportedConfigHashHex = report.RemoteConfigHashHex
	}
	previous.Sequence = report.Sequence
	previous.ReceivedAt = now
	if l.generation == ^uint64(0) {
		return ObserveResult{}, observeNotifications{}
	}
	nextGeneration := l.generation + 1
	urgentFlush := report.RemoteConfigStatus != nil ||
		(report.Components != nil && report.Components.Complete && !l.componentsReadyNotified) ||
		first
	if r.store != nil {
		key := observationKey{agentID: l.principal.AgentID(), enrollmentID: l.principal.EnrollmentID()}
		var accepted bool
		nextGeneration, accepted = r.enqueueObservation(key, nextGeneration, previous, urgentFlush)
		if !accepted {
			return ObserveResult{}, observeNotifications{}
		}
	}
	l.observation = previous
	l.generation = nextGeneration
	if report.EffectiveConfigPresent && report.EffectiveConfigHashHex != "" {
		l.effectiveConfigHashHex = report.EffectiveConfigHashHex
	}
	if report.RemoteConfigHashHex != "" {
		l.reportedConfigHashHex = report.RemoteConfigHashHex
	}

	if notify.remoteObs != nil && (report.RemoteConfigStatus != nil || report.EffectiveConfigPresent || report.Healthy != nil) {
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
		notify.remoteEvent = &e
	}
	if notify.connObs != nil && (previous.Components.Complete && !l.componentsReadyNotified || descUpdated) {
		if previous.Components.Complete {
			l.componentsReadyNotified = true
		}
		notify.connEvent = &port.AgentConnectedEvent{
			AgentID:            l.principal.AgentID(),
			EnrollmentID:       l.principal.EnrollmentID(),
			Sequence:           report.Sequence,
			ComponentsComplete: previous.Components.Complete,
			ConnectedAt:        now,
		}
	}
	if notify.healthObs != nil && (report.HealthDetail != nil || report.Healthy != nil) {
		notify.healthEvent = &port.HealthReportEvent{
			AgentID:            l.principal.AgentID(),
			EnrollmentID:       l.principal.EnrollmentID(),
			Sequence:           report.Sequence,
			Healthy:            previous.HealthDetail.Healthy,
			StartTimeUnixNano:  previous.HealthDetail.StartTimeUnixNano,
			Status:             previous.HealthDetail.Status,
			LastError:          previous.HealthDetail.LastError,
			StatusTimeUnixNano: previous.HealthDetail.StatusTimeUnixNano,
			ServiceVersion:     previous.Description.ServiceVersion,
			Components:         toPortHealthEntries(previous.HealthDetail.Components),
			ReportedAt:         now,
		}
	}
	if notify.hardwareObs != nil && hardwareUpdated {
		descCopy := previous.Description
		if descCopy.IPAddresses != nil {
			descCopy.IPAddresses = slices.Clone(descCopy.IPAddresses)
		}
		notify.hardwareEvent = &port.AgentHardwareEvent{
			AgentID:     l.principal.AgentID(),
			Description: descCopy,
			ObservedAt:  now,
		}
	}
	return ObserveResult{Accepted: true, RequestFullState: first || gap, RequestAvailableComponents: needsComponents(previous)}, notify
}

func hasAnyHardwareMetadata(d Description) bool {
	return d.OS != "" ||
		d.OSVersion != "" ||
		d.Architecture != "" ||
		d.Vendor != "" ||
		d.SerialNumber != "" ||
		d.PrimaryIP != "" ||
		len(d.IPAddresses) > 0 ||
		d.Hostname != ""
}

func hardwareMetadataChanged(prev, next Description) bool {
	return prev.OS != next.OS ||
		prev.OSVersion != next.OSVersion ||
		prev.Architecture != next.Architecture ||
		prev.Vendor != next.Vendor ||
		prev.SerialNumber != next.SerialNumber ||
		prev.PrimaryIP != next.PrimaryIP ||
		!slices.Equal(prev.IPAddresses, next.IPAddresses) ||
		prev.Hostname != next.Hostname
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
