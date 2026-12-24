// Package adapters translates configuration and identity boundaries into rollout ports.
package adapters

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	configport "github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/application/port"
	configdomain "github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
	identityport "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/session"
	identitydomain "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	rolloutport "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
)

// ConfigurationRevisionReader reads validated immutable revisions from configuration storage.
type ConfigurationRevisionReader struct {
	Store configport.RevisionStore
}

// GetValidatedRevision loads a validated revision snapshot for rollout delivery.
func (r ConfigurationRevisionReader) GetValidatedRevision(ctx context.Context, revisionID string) (rolloutport.RevisionSnapshot, error) {
	if r.Store == nil {
		return rolloutport.RevisionSnapshot{}, fmt.Errorf("%w: configuration revision store is unavailable", domain.ErrStoreUnavailable)
	}
	rev, err := r.Store.GetByID(ctx, revisionID)
	if err != nil {
		if errors.Is(err, configdomain.ErrRevisionNotFound) {
			return rolloutport.RevisionSnapshot{}, domain.ErrRevisionNotFound
		}
		if errors.Is(err, configdomain.ErrStoreUnavailable) {
			return rolloutport.RevisionSnapshot{}, domain.ErrStoreUnavailable
		}
		return rolloutport.RevisionSnapshot{}, err
	}
	required := make([]rolloutport.RevisionComponent, 0, len(rev.RequiredComponents))
	for _, c := range rev.RequiredComponents {
		required = append(required, rolloutport.RevisionComponent{Kind: c.Kind, Type: c.Type})
	}
	return rolloutport.RevisionSnapshot{
		ConfigID:           rev.ConfigID,
		RevisionID:         rev.RevisionID,
		Version:            rev.Version,
		SHA256:             rev.SHA256,
		RawYAML:            rev.RawYAML,
		RequiredComponents: required,
		ReferencedEnvVars:  slices.Clone(rev.ReferencedEnvVars),
	}, nil
}

// IdentityAgentDelivery bridges rollout to identity runtime persistence and live command routing.
type IdentityAgentDelivery struct {
	Registry *session.Registry
	Router   identityport.LiveCommandRouter
	Reader   identityport.AgentRuntimeReader
	Now      func() time.Time
}

func (d IdentityAgentDelivery) nowUTC() time.Time {
	if d.Now != nil {
		return d.Now().UTC()
	}
	return time.Now().UTC()
}

// CheckLiveCompatibility checks the agent's persisted + live runtime, OS, and AvailableComponents.
func (d IdentityAgentDelivery) CheckLiveCompatibility(ctx context.Context, agentID string, required []rolloutport.RevisionComponent) (rolloutport.CompatibilityCheck, error) {
	id, err := identitydomain.ParseAgentID(agentID)
	if err != nil {
		return rolloutport.CompatibilityCheck{}, fmt.Errorf("%w: invalid agent_id", domain.ErrInvalidRequest)
	}

	if d.Reader != nil {
		snap, found, loadErr := d.Reader.LoadAgentRuntime(ctx, id)
		if loadErr != nil {
			return rolloutport.CompatibilityCheck{}, fmt.Errorf("%w: %v", domain.ErrStoreUnavailable, loadErr)
		}
		if !found || !snap.Active {
			return rolloutport.CompatibilityCheck{Live: false}, nil
		}
		obs := snap.Observation
		live := identitydomain.IsOnlineAt(snap.LastSeenAt, d.nowUTC())
		if d.Registry != nil {
			if eid, ok := d.Registry.CurrentEnrollmentID(id); ok && eid == snap.EnrollmentID {
				live = true
				if ramObs, hasRAM := d.Registry.GetObservation(id, eid); hasRAM && ramObs.ReceivedAt.After(obs.ReceivedAt) {
					obs = ramObs
				}
			}
		}
		osName := obs.Description.OS
		if osName != "" && osName != "linux" && osName != "windows" {
			return rolloutport.CompatibilityCheck{
				EnrollmentID: snap.EnrollmentID,
				Live:         live,
				OS:           osName,
				Compatible:   false,
				Reason:       "NON_LINUX_REMOTE_CONFIG_UNSUPPORTED",
			}, nil
		}
		reqComponents := make([]identitydomain.ComponentRef, 0, len(required))
		for _, c := range required {
			reqComponents = append(reqComponents, identitydomain.ComponentRef{Kind: c.Kind, Type: c.Type})
		}
		if obs.Description.ServiceName == "" ||
			obs.Description.ServiceVersion == "" ||
			obs.AdvertisedCapabilities&session.ReportsAvailableComponents == 0 ||
			obs.AdvertisedCapabilities&session.AcceptsRemoteConfig == 0 {
			return rolloutport.CompatibilityCheck{
				EnrollmentID: snap.EnrollmentID,
				Live:         live,
				OS:           osName,
				Compatible:   false,
				Reason:       "RUNTIME_NOT_ELIGIBLE",
			}, nil
		}
		compRes := obs.Components.Check(reqComponents)
		missing := make([]rolloutport.RevisionComponent, 0, len(compRes.Missing))
		for _, m := range compRes.Missing {
			missing = append(missing, rolloutport.RevisionComponent{Kind: m.Kind, Type: m.Type})
		}
		return rolloutport.CompatibilityCheck{
			EnrollmentID:           snap.EnrollmentID,
			Live:                   live,
			OS:                     osName,
			Compatible:             compRes.Compatible,
			Reason:                 compRes.Reason,
			Missing:                missing,
			ConfiguredEnvKeys:      slices.Clone(obs.Description.ConfiguredEnvKeys),
			LiveReportedHashHex:    obs.ReportedConfigHashHex,
			LiveEffectiveHashHex:   obs.EffectiveConfigHashHex,
			LiveRemoteConfigStatus: obs.RemoteConfigStatus,
			LiveHealthy:            obs.Health == "HEALTHY",
		}, nil
	}

	if d.Registry == nil {
		return rolloutport.CompatibilityCheck{}, fmt.Errorf("%w: OpAMP session registry unavailable", domain.ErrAgentOffline)
	}
	enrollmentID, online := d.Registry.CurrentEnrollmentID(id)
	if !online {
		return rolloutport.CompatibilityCheck{Live: false}, nil
	}
	now := d.nowUTC()
	obs, hasObs := d.Registry.GetObservation(id, enrollmentID)
	osName := ""
	if hasObs {
		osName = obs.Description.OS
	}
	if osName != "" && osName != "linux" && osName != "windows" {
		return rolloutport.CompatibilityCheck{
			EnrollmentID: enrollmentID,
			Live:         true,
			OS:           osName,
			Compatible:   false,
			Reason:       "NON_LINUX_REMOTE_CONFIG_UNSUPPORTED",
		}, nil
	}

	reqComponents := make([]identitydomain.ComponentRef, 0, len(required))
	for _, c := range required {
		reqComponents = append(reqComponents, identitydomain.ComponentRef{Kind: c.Kind, Type: c.Type})
	}
	res := d.Registry.CheckCompatibility(id, enrollmentID, reqComponents, now)
	missing := make([]rolloutport.RevisionComponent, 0, len(res.Missing))
	for _, m := range res.Missing {
		missing = append(missing, rolloutport.RevisionComponent{Kind: m.Kind, Type: m.Type})
	}
	reportedHex, effectiveHex, rcStatus, healthy := d.Registry.GetLiveConfigEvidence(id, enrollmentID)
	return rolloutport.CompatibilityCheck{
		EnrollmentID:           enrollmentID,
		Live:                   true,
		OS:                     osName,
		Compatible:             res.Compatible,
		Reason:                 res.Reason,
		Missing:                missing,
		ConfiguredEnvKeys:      slices.Clone(obs.Description.ConfiguredEnvKeys),
		LiveReportedHashHex:    reportedHex,
		LiveEffectiveHashHex:   effectiveHex,
		LiveRemoteConfigStatus: rcStatus,
		LiveHealthy:            healthy,
	}, nil
}

// PushRemoteConfig pushes raw OTel YAML and its 32-byte SHA-256 hash over LiveCommandRouter.
func (d IdentityAgentDelivery) PushRemoteConfig(ctx context.Context, agentID, enrollmentID string, cfgHash []byte, rawYAML []byte) error {
	id, err := identitydomain.ParseAgentID(agentID)
	if err != nil {
		return fmt.Errorf("%w: invalid agent_id", domain.ErrInvalidRequest)
	}
	var pushErr error
	switch {
	case d.Router != nil:
		pushErr = d.Router.PushRemoteConfig(ctx, id, enrollmentID, cfgHash, rawYAML)
	case d.Registry != nil:
		pushErr = d.Registry.PushRemoteConfig(ctx, id, enrollmentID, cfgHash, rawYAML)
	default:
		return domain.ErrAgentOffline
	}
	if pushErr == nil {
		return nil
	}
	if errors.Is(pushErr, session.ErrAgentOffline) {
		return domain.ErrAgentOffline
	}
	return errors.Join(domain.ErrDeliveryFailed, pushErr)
}

// IdentityAgentDirectory adapts persisted identity_agents (+ live hub) to rollout port.AgentDirectoryPort.
type IdentityAgentDirectory struct {
	Registry *session.Registry
	Reader   identityport.AgentRuntimeReader
	Now      func() time.Time
}

func (d IdentityAgentDirectory) nowUTC() time.Time {
	if d.Now != nil {
		return d.Now().UTC()
	}
	return time.Now().UTC()
}

// ListAgents returns all active Agents (online and offline) with selector attributes and config hashes.
func (d IdentityAgentDirectory) ListAgents() []rolloutport.LiveAgent {
	if d.Reader != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		snaps, err := d.Reader.ListActiveAgentRuntimes(ctx)
		if err == nil {
			return d.mergeSnapshots(snaps)
		}
	}
	if d.Registry == nil {
		return nil
	}
	raw := d.Registry.ListLiveAgents()
	out := make([]rolloutport.LiveAgent, 0, len(raw))
	for _, a := range raw {
		la := toLiveAgent(a)
		la.Online = true
		out = append(out, la)
	}
	return out
}

// GetAgentsByIDs batch-resolves active Agents by ID using one round-trip when supported by the reader.
func (d IdentityAgentDirectory) GetAgentsByIDs(ctx context.Context, agentIDs []string) map[string]rolloutport.LiveAgent {
	out := make(map[string]rolloutport.LiveAgent, len(agentIDs))
	if len(agentIDs) == 0 {
		return out
	}
	wanted := make(map[string]struct{}, len(agentIDs))
	parsedIDs := make([]identitydomain.AgentID, 0, len(agentIDs))
	for _, rawID := range agentIDs {
		id, err := identitydomain.ParseAgentID(rawID)
		if err != nil {
			continue
		}
		key := id.String()
		if _, exists := wanted[key]; exists {
			continue
		}
		wanted[key] = struct{}{}
		parsedIDs = append(parsedIDs, id)
	}
	if len(parsedIDs) == 0 {
		return out
	}

	if d.Reader != nil {
		if ctx == nil {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
		}
		if batchReader, ok := d.Reader.(identityport.BatchAgentRuntimeReader); ok {
			snapMap, err := batchReader.LoadAgentRuntimes(ctx, parsedIDs)
			if err == nil {
				snaps := make([]identitydomain.AgentRuntimeSnapshot, 0, len(snapMap))
				for _, snap := range snapMap {
					if snap.Active {
						snaps = append(snaps, snap)
					}
				}
				for _, item := range d.mergeSnapshots(snaps) {
					out[item.AgentID] = item
				}
				return out
			}
		}
		for _, id := range parsedIDs {
			if item, ok := d.GetAgent(id.String()); ok {
				out[id.String()] = item
			}
		}
		return out
	}

	if d.Registry == nil {
		return out
	}
	for _, a := range d.Registry.ListLiveAgents() {
		key := a.AgentID.String()
		if _, ok := wanted[key]; ok {
			la := toLiveAgent(a)
			la.Online = true
			out[key] = la
		}
	}
	return out
}

func (d IdentityAgentDirectory) mergeSnapshots(snaps []identitydomain.AgentRuntimeSnapshot) []rolloutport.LiveAgent {
	now := d.nowUTC()
	liveByID := make(map[string]identitydomain.LiveAgentDescriptor)
	if d.Registry != nil {
		for _, la := range d.Registry.ListLiveAgents() {
			liveByID[la.AgentID.String()] = la
		}
	}
	out := make([]rolloutport.LiveAgent, 0, len(snaps))
	for _, snap := range snaps {
		item := snapToLiveAgent(snap, now)
		if la, ok := liveByID[item.AgentID]; ok && la.EnrollmentID == item.EnrollmentID {
			item = mergeLiveDescriptor(item, la)
		}
		out = append(out, item)
	}
	return out
}

func snapToLiveAgent(snap identitydomain.AgentRuntimeSnapshot, now time.Time) rolloutport.LiveAgent {
	return rolloutport.LiveAgent{
		AgentID:                snap.AgentID.String(),
		EnrollmentID:           snap.EnrollmentID,
		Online:                 identitydomain.IsOnlineAt(snap.LastSeenAt, now),
		OS:                     snap.Observation.Description.OS,
		Arch:                   snap.Observation.Description.Architecture,
		Env:                    snap.Observation.Description.Env,
		Hostname:               snap.Observation.Description.Hostname,
		HostTags:               maps.Clone(snap.Observation.Description.HostTags),
		ComponentsComplete:     snap.Observation.Components.Complete,
		EffectiveConfigHashHex: snap.Observation.EffectiveConfigHashHex,
		ReportedConfigHashHex:  snap.Observation.ReportedConfigHashHex,
	}
}

func mergeLiveDescriptor(item rolloutport.LiveAgent, la identitydomain.LiveAgentDescriptor) rolloutport.LiveAgent {
	item.Online = true
	if la.OS != "" {
		item.OS = la.OS
	}
	if la.Env != "" {
		item.Env = la.Env
	}
	if len(la.HostTags) > 0 {
		item.HostTags = maps.Clone(la.HostTags)
	}
	item.ComponentsComplete = item.ComponentsComplete || la.ComponentsComplete
	if la.EffectiveConfigHashHex != "" {
		item.EffectiveConfigHashHex = la.EffectiveConfigHashHex
	}
	if la.ReportedConfigHashHex != "" {
		item.ReportedConfigHashHex = la.ReportedConfigHashHex
	}
	return item
}

// GetAgent returns one active Agent's descriptor by ID.
func (d IdentityAgentDirectory) GetAgent(agentID string) (rolloutport.LiveAgent, bool) {
	if d.Reader != nil {
		id, err := identitydomain.ParseAgentID(agentID)
		if err != nil {
			return rolloutport.LiveAgent{}, false
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		snap, found, loadErr := d.Reader.LoadAgentRuntime(ctx, id)
		if loadErr == nil && found && snap.Active {
			item := snapToLiveAgent(snap, d.nowUTC())
			if d.Registry != nil {
				if eid, ok := d.Registry.CurrentEnrollmentID(id); ok && eid == item.EnrollmentID {
					item.Online = true
					if obs, hasObs := d.Registry.GetObservation(id, eid); hasObs {
						if obs.Description.OS != "" {
							item.OS = obs.Description.OS
						}
						if obs.Description.Architecture != "" {
							item.Arch = obs.Description.Architecture
						}
						if obs.Description.Env != "" {
							item.Env = obs.Description.Env
						}
						if obs.Description.Hostname != "" {
							item.Hostname = obs.Description.Hostname
						}
						if len(obs.Description.HostTags) > 0 {
							item.HostTags = maps.Clone(obs.Description.HostTags)
						}
						item.ComponentsComplete = item.ComponentsComplete || obs.Components.Complete
						if obs.EffectiveConfigHashHex != "" {
							item.EffectiveConfigHashHex = obs.EffectiveConfigHashHex
						}
						if obs.ReportedConfigHashHex != "" {
							item.ReportedConfigHashHex = obs.ReportedConfigHashHex
						}
					}
				}
			}
			return item, true
		}
	}
	if d.Registry == nil {
		return rolloutport.LiveAgent{}, false
	}
	for _, a := range d.Registry.ListLiveAgents() {
		if a.AgentID.String() == agentID {
			la := toLiveAgent(a)
			la.Online = true
			return la, true
		}
	}
	return rolloutport.LiveAgent{}, false
}

func toLiveAgent(a identitydomain.LiveAgentDescriptor) rolloutport.LiveAgent {
	return rolloutport.LiveAgent{
		AgentID:                a.AgentID.String(),
		EnrollmentID:           a.EnrollmentID,
		Online:                 true,
		OS:                     a.OS,
		Env:                    a.Env,
		HostTags:               a.HostTags,
		ComponentsComplete:     a.ComponentsComplete,
		EffectiveConfigHashHex: a.EffectiveConfigHashHex,
		ReportedConfigHashHex:  a.ReportedConfigHashHex,
	}
}
