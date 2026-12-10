package port

import (
	"context"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// AgentReader provides canonical secret-free lookup of a Fleet Agent.
type AgentReader interface {
	GetByID(ctx context.Context, agentID domain.AgentID) (domain.Agent, error)
}
