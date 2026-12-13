package port

import (
	"context"
	"errors"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

var (
	// ErrAgentOffline indicates no live authenticated OpAMP lease for push delivery.
	ErrAgentOffline = errors.New("agent does not have a live OpAMP session")
	// ErrRemotePushFailed indicates the live OpAMP socket rejected the RemoteConfig send.
	ErrRemotePushFailed = errors.New("failed to push RemoteConfig over OpAMP session")
)

// RouteHookBinder registers callbacks when an Agent binds or unbinds a live local session.
type RouteHookBinder interface {
	SetRouteHooks(onBound, onUnbound func(domain.AgentID))
	HasLiveSession(agentID domain.AgentID) bool
}

// LiveCommandRouter routes ephemeral live OpAMP commands to the instance holding the
// Agent's active WebSocket connection (RAM in single-replica Phase 1; wrapped with
// NATS Core Request-Reply in Phase 3 without changing downstream business logic).
type LiveCommandRouter interface {
	PushRemoteConfig(ctx context.Context, agentID domain.AgentID, enrollmentID string, cfgHash []byte, rawYAML []byte) error
	SendCustomMessage(ctx context.Context, req CustomMessageRequest) (CustomMessageResponse, error)
	SendRestartCommand(ctx context.Context, agentID domain.AgentID) (uint64, error)
	InvalidateEnrollment(ctx context.Context, agentID domain.AgentID, enrollmentID string) error
}
