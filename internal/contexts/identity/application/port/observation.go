package port

import (
	"context"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// ObservationStore stores only normalized latest evidence per exact enrollment.
// A single active Fleet process owns writes; no distributed lease is implied.
type ObservationStore interface {
	SaveObservation(context.Context, domain.AgentID, string, uint64, domain.Observation) (bool, error)
	LoadObservation(context.Context, domain.AgentID, string) (domain.Observation, uint64, bool, error)
}
