// Package adapters bridges operations ports to identity OpAMP transport without circular dependencies.
package adapters

import (
	"context"
	"errors"
	"fmt"

	identityport "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/session"
	identitydomain "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/domain"
)

// IdentityCustomMessageClient implements operations port.CustomMessageClient over LiveCommandRouter / session.Registry.
type IdentityCustomMessageClient struct {
	Registry *session.Registry
	Router   identityport.LiveCommandRouter
}

// SendCustomMessage validates agent UUID, dispatches synchronous OpAMP CustomMessage,
// and maps identity transport errors to operations domain sentinels.
func (c IdentityCustomMessageClient) SendCustomMessage(
	ctx context.Context,
	agentID, capability, msgType, correlationID string,
	payload []byte,
) ([]byte, error) {
	if c.Router == nil && c.Registry == nil {
		return nil, fmt.Errorf("%w: identity session registry is unavailable", domain.ErrPreviewUnavailable)
	}
	parsedID, err := identitydomain.ParseAgentID(agentID)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid agent_id", domain.ErrInvalidRequest)
	}

	req := identityport.CustomMessageRequest{
		AgentID:       parsedID,
		Capability:    capability,
		Type:          msgType,
		CorrelationID: correlationID,
		Data:          payload,
	}
	var resp identityport.CustomMessageResponse
	if c.Router != nil {
		resp, err = c.Router.SendCustomMessage(ctx, req)
	} else {
		resp, err = c.Registry.SendCustomMessage(ctx, req)
	}
	if err != nil {
		switch {
		case errors.Is(err, session.ErrAgentOffline):
			return nil, domain.ErrAgentOffline
		case errors.Is(err, identityport.ErrCapabilityUnsupported):
			return nil, domain.ErrCapabilityUnsupported
		case errors.Is(err, identityport.ErrCustomMessageTimeout):
			return nil, domain.ErrSnapshotTimeout
		case errors.Is(err, identityport.ErrCustomMessageBusy):
			return nil, domain.ErrSnapshotBusy
		case errors.Is(err, identityport.ErrCustomMessagePayloadTooLarge):
			return nil, fmt.Errorf("%w: %v", domain.ErrInvalidRequest, err)
		default:
			return nil, fmt.Errorf("%w: %v", domain.ErrPreviewFailed, err)
		}
	}
	return resp.Data, nil
}
