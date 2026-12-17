package port

import (
	"context"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// AgentObservationBatchItem holds one coalesced observation update to persist in identity_agents.
type AgentObservationBatchItem struct {
	AgentID      domain.AgentID
	EnrollmentID string
	Generation   uint64
	Observation  domain.Observation
}

// ObservationStore stores normalized latest evidence in identity_agents.
type ObservationStore interface {
	SaveObservation(context.Context, domain.AgentID, string, uint64, domain.Observation) (bool, error)
	LoadObservation(context.Context, domain.AgentID, string) (domain.Observation, uint64, bool, error)
}

// BulkObservationStore supports batched writes of coalesced observations.
type BulkObservationStore interface {
	ObservationStore
	SaveObservationsBulk(ctx context.Context, items []AgentObservationBatchItem) error
}

// AgentRuntimeReader reads persisted Agent runtime metadata, capabilities, and health from storage.
type AgentRuntimeReader interface {
	LoadAgentRuntime(ctx context.Context, id domain.AgentID) (domain.AgentRuntimeSnapshot, bool, error)
	ListActiveAgentRuntimes(ctx context.Context) ([]domain.AgentRuntimeSnapshot, error)
}

// BatchAgentRuntimeReader optionally reads persisted runtime snapshots for a set of Agent IDs.
type BatchAgentRuntimeReader interface {
	LoadAgentRuntimes(ctx context.Context, ids []domain.AgentID) (map[domain.AgentID]domain.AgentRuntimeSnapshot, error)
}
