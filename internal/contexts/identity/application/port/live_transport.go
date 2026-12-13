package port

import (
	"context"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// LiveCommandRouter routes ephemeral live OpAMP commands to the instance holding the
// Agent's active WebSocket connection (RAM in single-replica Phase 1; wrapped with
// NATS Core Request-Reply in Phase 3 without changing downstream business logic).
type LiveCommandRouter interface {
	PushRemoteConfig(ctx context.Context, agentID domain.AgentID, enrollmentID string, cfgHash []byte, rawYAML []byte) error
	SendCustomMessage(ctx context.Context, req CustomMessageRequest) (CustomMessageResponse, error)
	SendRestartCommand(ctx context.Context, agentID domain.AgentID) (uint64, error)
	InvalidateEnrollment(ctx context.Context, agentID domain.AgentID, enrollmentID string) error
}
