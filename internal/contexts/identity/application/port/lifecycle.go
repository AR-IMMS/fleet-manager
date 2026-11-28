package port

import (
	"context"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// EnrollmentGateTransition is the immutable acquisition snapshot returned to Core.
// Version fences subsequent mutations; ActiveBindingID identifies the OpAMP
// credential generation, not the Agent installation. Replays return the same
// snapshot even if the operation has already completed.
type EnrollmentGateTransition struct {
	NodeID               string
	OperationID          string
	Version              int64
	PreviousState        domain.EnrollmentGateStatus
	ActiveInstallationID string
	ActiveBindingID      string
}

// ChangeEnrollmentGateCommand carries a Core operation that opens or closes one Node gate.
type ChangeEnrollmentGateCommand struct {
	OperationID string
	NodeID      string
	Status      domain.EnrollmentGateStatus
}

// EnrollmentGateStore persists business-level concurrency barriers and canonical
// operation outcomes. Implementations must atomically commit gate changes and
// replay records; the port does not own workflow scheduling or execution state.
type EnrollmentGateStore interface {
	// ChangeGate applies a standalone transition, replaying the original result.
	ChangeGate(context.Context, ChangeEnrollmentGateCommand) (domain.EnrollmentGate, error)
	// CloseGate acquires ownership for nodeID and operationID and returns a fence.
	CloseGate(ctx context.Context, nodeID, operationID string) (EnrollmentGateTransition, error)
	// CompleteGate releases the exact owner/version and records the target state.
	// Identical completed retries succeed without mutating the current gate.
	CompleteGate(ctx context.Context, nodeID, operationID string, version int64, state domain.EnrollmentGateStatus) error
}
