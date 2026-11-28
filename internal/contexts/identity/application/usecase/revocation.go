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
