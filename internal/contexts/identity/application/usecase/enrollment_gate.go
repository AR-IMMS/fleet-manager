package usecase

import (
	"context"
	"fmt"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// ManageEnrollmentGateUseCase validates lifecycle commands at the application
// boundary. Atomic ownership, fencing and canonical replay are delegated to
// the store; no database transaction spans the caller’s lifecycle workflow.
type ManageEnrollmentGateUseCase struct {
	Store     port.EnrollmentGateStore
	Lifetimes EnrollmentLifetimes
}

// Change records an idempotent Core lifecycle gate operation.
func (s ManageEnrollmentGateUseCase) Change(ctx context.Context, command port.ChangeEnrollmentGateCommand) (domain.EnrollmentGate, error) {
	if err := s.Lifetimes.validate(s.Store != nil); err != nil {
		return domain.EnrollmentGate{}, err
	}
	if ctx == nil || validateEnrollmentInput(command.OperationID, "operation ID") != nil || validateEnrollmentInput(command.NodeID, "Node ID") != nil {
		return domain.EnrollmentGate{}, fmt.Errorf("enrollment gate operation is invalid")
	}
	if command.Status != domain.EnrollmentGateOpen && command.Status != domain.EnrollmentGateClosed {
		return domain.EnrollmentGate{}, fmt.Errorf("enrollment gate status is invalid")
	}
	return s.Store.ChangeGate(ctx, command)
}

// Close fences new invitations and exchanges and returns the original gate and
// binding snapshot. Replaying a completed operation does not reacquire ownership.
func (s ManageEnrollmentGateUseCase) Close(ctx context.Context, nodeID, operationID string) (port.EnrollmentGateTransition, error) {
	if err := s.Lifetimes.validate(s.Store != nil); err != nil {
		return port.EnrollmentGateTransition{}, err
	}
	if ctx == nil || validateEnrollmentInput(nodeID, "Node ID") != nil || validateEnrollmentInput(operationID, "operation ID") != nil {
		return port.EnrollmentGateTransition{}, fmt.Errorf("enrollment gate operation is invalid")
	}
	return s.Store.CloseGate(ctx, nodeID, operationID)
}

// Complete commits or compensates a previously fenced gate transition. The
// caller chooses the target state according to business policy; persistence
// enforces ownership/version and rejects changed completion requests.
func (s ManageEnrollmentGateUseCase) Complete(ctx context.Context, nodeID, operationID string, version int64, state domain.EnrollmentGateStatus) error {
	if err := s.Lifetimes.validate(s.Store != nil); err != nil {
		return err
	}
	if ctx == nil || validateEnrollmentInput(nodeID, "Node ID") != nil || validateEnrollmentInput(operationID, "operation ID") != nil || version <= 0 || (state != domain.EnrollmentGateOpen && state != domain.EnrollmentGateClosed) {
		return fmt.Errorf("enrollment gate completion is invalid")
	}
	return s.Store.CompleteGate(ctx, nodeID, operationID, version, state)
}
