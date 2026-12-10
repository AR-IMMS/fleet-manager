package usecase

import (
	"context"
	"fmt"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// RevokeEnrollmentCredentialsUseCase fences a specific enrollment generation.
// Unlike installation-wide revocation, it is safe to retry after re-enrollment.
type RevokeEnrollmentCredentialsUseCase struct {
	Revoker port.EnrollmentCredentialRevoker
}

// Execute validates the target identity before delegating the atomic transition.
func (s RevokeEnrollmentCredentialsUseCase) Execute(ctx context.Context, command port.RevokeEnrollmentCommand) error {
	if s.Revoker == nil {
		return fmt.Errorf("enrollment credential revoker is required")
	}
	if ctx == nil || validateEnrollmentInput(command.NodeID, "Node ID") != nil || validateEnrollmentInput(command.ExpectedBindingID, "binding ID") != nil {
		return fmt.Errorf("enrollment revocation target is invalid")
	}
	if _, err := domain.ParseAgentID(command.AgentID); err != nil {
		return fmt.Errorf("enrollment revocation target is invalid: %w", err)
	}
	return s.Revoker.RevokeEnrollment(ctx, command)
}
