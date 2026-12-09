// Package adapters translates configuration and identity boundaries into rollout ports.
package adapters

import (
	"context"
	"errors"
	"fmt"
	"time"

	configport "github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/application/port"
	configdomain "github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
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
		RevisionID:         rev.RevisionID,
		SHA256:             rev.SHA256,
		RawYAML:            rev.RawYAML,
		RequiredComponents: required,
	}, nil
}

// IdentityAgentDelivery bridges rollout to live OpAMP leases without reversing dependency direction.
type IdentityAgentDelivery struct {
	Registry *session.Registry
	Now      func() time.Time
}

// CheckLiveCompatibility checks the agent's live OpAMP session, OS, and AvailableComponents.
func (d IdentityAgentDelivery) CheckLiveCompatibility(_ context.Context, agentID string, required []rolloutport.RevisionComponent) (rolloutport.CompatibilityCheck, error) {
	if d.Registry == nil {
		return rolloutport.CompatibilityCheck{}, fmt.Errorf("%w: OpAMP session registry unavailable", domain.ErrAgentOffline)
	}
	id, err := identitydomain.ParseAgentID(agentID)
	if err != nil {
		return rolloutport.CompatibilityCheck{}, fmt.Errorf("%w: invalid agent_id", domain.ErrInvalidRequest)
	}
	enrollmentID, online := d.Registry.CurrentEnrollmentID(id)
	if !online {
		return rolloutport.CompatibilityCheck{Live: false}, nil
	}
	now := time.Now().UTC()
	if d.Now != nil {
		now = d.Now().UTC()
	}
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
		LiveReportedHashHex:    reportedHex,
		LiveEffectiveHashHex:   effectiveHex,
		LiveRemoteConfigStatus: rcStatus,
		LiveHealthy:            healthy,
	}, nil
}

// PushRemoteConfig pushes raw OTel YAML and its 32-byte SHA-256 hash over the live lease.
func (d IdentityAgentDelivery) PushRemoteConfig(ctx context.Context, agentID, enrollmentID string, cfgHash []byte, rawYAML []byte) error {
	if d.Registry == nil {
		return domain.ErrAgentOffline
	}
	id, err := identitydomain.ParseAgentID(agentID)
	if err != nil {
		return fmt.Errorf("%w: invalid agent_id", domain.ErrInvalidRequest)
	}
	err = d.Registry.PushRemoteConfig(ctx, id, enrollmentID, cfgHash, rawYAML)
	if err == nil {
		return nil
	}
	if errors.Is(err, session.ErrAgentOffline) {
		return domain.ErrAgentOffline
	}
	return errors.Join(domain.ErrDeliveryFailed, err)
}

// IdentityAgentDirectory adapts identity session.Registry live descriptors to rollout port.AgentDirectoryPort.
type IdentityAgentDirectory struct {
	Registry *session.Registry
}

// ListAgents returns online Agents with normalized labels and config hashes.
func (d IdentityAgentDirectory) ListAgents() []rolloutport.LiveAgent {
	if d.Registry == nil {
		return nil
	}
	raw := d.Registry.ListLiveAgents()
	out := make([]rolloutport.LiveAgent, 0, len(raw))
	for _, a := range raw {
		out = append(out, toLiveAgent(a))
	}
	return out
}

// GetAgent returns one online Agent's descriptor by ID.
func (d IdentityAgentDirectory) GetAgent(agentID string) (rolloutport.LiveAgent, bool) {
	if d.Registry == nil {
		return rolloutport.LiveAgent{}, false
	}
	for _, a := range d.Registry.ListLiveAgents() {
		if a.AgentID.String() == agentID {
			return toLiveAgent(a), true
		}
	}
	return rolloutport.LiveAgent{}, false
}

func toLiveAgent(a identitydomain.LiveAgentDescriptor) rolloutport.LiveAgent {
	return rolloutport.LiveAgent{
		AgentID:                a.AgentID.String(),
		EnrollmentID:           a.EnrollmentID,
		OS:                     a.OS,
		Env:                    a.Env,
		HostTags:               a.HostTags,
		ComponentsComplete:     a.ComponentsComplete,
		EffectiveConfigHashHex: a.EffectiveConfigHashHex,
		ReportedConfigHashHex:  a.ReportedConfigHashHex,
	}
}
