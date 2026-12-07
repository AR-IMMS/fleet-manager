package usecase

import (
	"context"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// UnlinkInstallationUseCase releases the exact technical binding under a gate
// acquired by the caller. Business finalization and gate completion stay external.
type UnlinkInstallationUseCase struct {
	Store    port.UnlinkStore
	Sessions port.EnrollmentSessionInvalidator
}

// Execute rejects incomplete fences before delegating the atomic transition.
func (u UnlinkInstallationUseCase) Execute(ctx context.Context, cmd port.UnlinkInstallationCommand) error {
	if ctx == nil || cmd.GateVersion <= 0 {
		return domain.ErrEnrollmentConflict
	}
	for _, id := range []string{cmd.OperationID, cmd.NodeID, cmd.AgentID, cmd.ExpectedBindingID} {
		if validateEnrollmentInput(id, "unlink identity") != nil {
			return domain.ErrEnrollmentConflict
		}
	}
	if u.Store == nil {
		return domain.ErrEnrollmentUnavailable
	}
	if err := u.Store.UnlinkInstallation(ctx, cmd); err != nil {
		return err
	}
	if u.Sessions != nil {
		agentID, err := domain.ParseAgentID(cmd.AgentID)
		if err == nil {
			u.Sessions.InvalidateEnrollment(agentID, cmd.ExpectedBindingID)
		}
	}
	return nil
}
