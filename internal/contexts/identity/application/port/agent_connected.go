package port

import (
	"context"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// AgentConnectedEvent is emitted when an authenticated OpAMP Agent establishes a
// live online lease or completes its AvailableComponents inventory report.
type AgentConnectedEvent struct {
	AgentID            domain.AgentID
	EnrollmentID       string
	Sequence           uint64
	ComponentsComplete bool
	ConnectedAt        time.Time
}

// AgentConnectedObserver receives bounded Agent connection/readiness notifications
// without coupling identity to downstream orchestration contexts.
type AgentConnectedObserver interface {
	OnAgentConnected(ctx context.Context, event AgentConnectedEvent)
}

// AgentEnrolledEvent is emitted when an Agent completes enrollment exchange.
type AgentEnrolledEvent struct {
	AgentID      domain.AgentID
	EnrollmentID string
	NodeID       string
	EnrolledAt   time.Time
}

// AgentEnrolledObserver receives AgentEnrolled notifications without coupling identity to rollout.
type AgentEnrolledObserver interface {
	OnAgentEnrolled(ctx context.Context, event AgentEnrolledEvent)
}
