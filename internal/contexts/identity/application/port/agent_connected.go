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
