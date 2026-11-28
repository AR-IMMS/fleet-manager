package usecase

import (
	"context"
	"fmt"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
)

// RevokeAgentCredentialsUseCase coordinates credential revocation.
type RevokeAgentCredentialsUseCase struct {
	Revoker port.CredentialRevoker
}

// Execute fences every active credential belonging to an installation.
func (s RevokeAgentCredentialsUseCase) Execute(ctx context.Context, agentID string) error {
	if s.Revoker == nil {
		return fmt.Errorf("credential revoker is required")
	}
	if ctx == nil || validateEnrollmentInput(agentID, "Agent ID") != nil {
		return fmt.Errorf("enrollment Agent ID is invalid")
	}
	return s.Revoker.RevokeAgent(ctx, agentID)
}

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
	if ctx == nil || validateEnrollmentInput(command.AgentID, "Agent ID") != nil || validateEnrollmentInput(command.NodeID, "Node ID") != nil || validateEnrollmentInput(command.ExpectedBindingID, "binding ID") != nil {
		return fmt.Errorf("enrollment revocation target is invalid")
	}
	return s.Revoker.RevokeEnrollment(ctx, command)
}
