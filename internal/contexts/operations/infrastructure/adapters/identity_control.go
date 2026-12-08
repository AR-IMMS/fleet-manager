package adapters

import (
	"context"
	"errors"
	"fmt"

	identityport "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/session"
	identitydomain "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/domain"
)

// IdentityControlClient adapts identity session.Registry to operations port.AgentControlClient.
type IdentityControlClient struct {
	Registry *session.Registry
}

// LiveHealth inspects process-local live OpAMP Health evidence for agentID.
func (a IdentityControlClient) LiveHealth(agentID string) (port.AgentLiveHealth, bool) {
	if a.Registry == nil {
		return port.AgentLiveHealth{}, false
	}
	parsedID, err := identitydomain.ParseAgentID(agentID)
	if err != nil {
		return port.AgentLiveHealth{}, false
	}
	snap, live := a.Registry.LiveHealth(parsedID)
	if !live {
		return port.AgentLiveHealth{}, false
	}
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
		Components:         comps,
		ReportedAt:         snap.ReportedAt,
	}, true
}

// SendRestartCommand dispatches native OpAMP CommandType_Restart through identity session.Registry.
func (a IdentityControlClient) SendRestartCommand(ctx context.Context, agentID string) (uint64, error) {
	if a.Registry == nil {
		return 0, fmt.Errorf("%w: identity registry is unavailable", domain.ErrAgentOffline)
	}
	parsedID, err := identitydomain.ParseAgentID(agentID)
	if err != nil {
		return 0, fmt.Errorf("%w: invalid agent_id", domain.ErrInvalidRequest)
	}
	prevStart, sendErr := a.Registry.SendRestartCommand(ctx, parsedID)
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
