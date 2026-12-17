package adapters

import (
	"context"
	"errors"
	"fmt"
	"time"

	identityport "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/session"
	identitydomain "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/domain"
)

// IdentityControlClient adapts identity session.Registry, persisted runtime reader, and live command router
// to operations port.AgentControlClient.
type IdentityControlClient struct {
	Registry *session.Registry
	Router   identityport.LiveCommandRouter
	Reader   identityport.AgentRuntimeReader
	Now      func() time.Time
}

func (a IdentityControlClient) nowUTC() time.Time {
	if a.Now != nil {
		return a.Now().UTC()
	}
	return time.Now().UTC()
}

// LiveHealth inspects process-local live OpAMP Health evidence first and falls back to persisted identity runtime state.
func (a IdentityControlClient) LiveHealth(agentID string) (port.AgentLiveHealth, bool) {
	parsedID, err := identitydomain.ParseAgentID(agentID)
	if err != nil {
		return port.AgentLiveHealth{}, false
	}
	if a.Registry != nil {
		if snap, live := a.Registry.LiveHealth(parsedID); live {
			comps := make([]domain.ComponentHealth, len(snap.Components))
			for i, c := range snap.Components {
				comps[i] = domain.ComponentHealth{
					ComponentID:        c.ComponentID,
					Kind:               c.Kind,
					Pipeline:           c.Pipeline,
					Status:             c.Status,
					Healthy:            c.Healthy,
					LastError:          c.LastError,
					StatusTimeUnixNano: c.StatusTimeUnixNano,
				}
			}
			return port.AgentLiveHealth{
				Live:               true,
				RestartSupported:   snap.RestartSupported,
				Healthy:            snap.Healthy,
				StartTimeUnixNano:  snap.StartTimeUnixNano,
				Status:             snap.Status,
				StatusTimeUnixNano: snap.StatusTimeUnixNano,
				LastError:          snap.LastError,
				OS:                 snap.OS,
				Architecture:       snap.Architecture,
				ServiceVersion:     snap.ServiceVersion,
				Components:         comps,
				ReportedAt:         snap.ReportedAt,
			}, true
		}
	}
	if a.Reader == nil {
		return port.AgentLiveHealth{}, false
	}
	snap, found, loadErr := a.Reader.LoadAgentRuntime(context.Background(), parsedID)
	if loadErr != nil || !found || !snap.Active || !identitydomain.IsOnlineAt(snap.LastSeenAt, a.nowUTC()) {
		return port.AgentLiveHealth{}, false
	}
	obs := snap.Observation
	detail := obs.HealthDetail
	comps := make([]domain.ComponentHealth, len(detail.Components))
	for i, c := range detail.Components {
		comps[i] = domain.ComponentHealth{
			ComponentID:        c.ComponentID,
			Kind:               c.Kind,
			Pipeline:           c.Pipeline,
			Status:             c.Status,
			Healthy:            c.Healthy,
			LastError:          c.LastError,
			StatusTimeUnixNano: c.StatusTimeUnixNano,
		}
	}
	healthy := detail.Healthy
	if !healthy && obs.Health == "HEALTHY" && detail.Status == "" {
		healthy = true
	}
	reportedAt := obs.HealthAt
	if reportedAt.IsZero() {
		reportedAt = snap.LastSeenAt
	}
	return port.AgentLiveHealth{
		Live:               true,
		RestartSupported:   obs.AdvertisedCapabilities&session.AcceptsRestartCommand != 0,
		Healthy:            healthy,
		StartTimeUnixNano:  detail.StartTimeUnixNano,
		Status:             detail.Status,
		StatusTimeUnixNano: detail.StatusTimeUnixNano,
		LastError:          detail.LastError,
		OS:                 obs.Description.OS,
		Architecture:       obs.Description.Architecture,
		ServiceVersion:     obs.Description.ServiceVersion,
		Components:         comps,
		ReportedAt:         reportedAt,
	}, true
}

// SendRestartCommand dispatches native OpAMP CommandType_Restart through LiveCommandRouter (or Registry fallback).
func (a IdentityControlClient) SendRestartCommand(ctx context.Context, agentID string) (uint64, error) {
	if a.Router == nil && a.Registry == nil {
		return 0, fmt.Errorf("%w: identity registry is unavailable", domain.ErrAgentOffline)
	}
	parsedID, err := identitydomain.ParseAgentID(agentID)
	if err != nil {
		return 0, fmt.Errorf("%w: invalid agent_id", domain.ErrInvalidRequest)
	}
	var prevStart uint64
	var sendErr error
	if a.Router != nil {
		prevStart, sendErr = a.Router.SendRestartCommand(ctx, parsedID)
	} else {
		prevStart, sendErr = a.Registry.SendRestartCommand(ctx, parsedID)
	}
	if sendErr != nil {
		switch {
		case errors.Is(sendErr, session.ErrAgentOffline):
			return 0, domain.ErrAgentOffline
		case errors.Is(sendErr, identityport.ErrRestartCommandUnsupported):
			return 0, domain.ErrRestartUnsupported
		default:
			return 0, sendErr
		}
	}
	return prevStart, nil
}
