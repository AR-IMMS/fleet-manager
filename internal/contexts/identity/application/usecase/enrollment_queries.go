package usecase

import (
	"context"
	"fmt"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// QueryEnrollmentUseCase coordinates secret-free enrollment and Agent registry queries.
type QueryEnrollmentUseCase struct {
	Reader    port.EnrollmentReader
	Lifetimes EnrollmentLifetimes
}

// GetStatus returns the secret-free state Core needs to reconcile its own lifecycle journal.
func (s QueryEnrollmentUseCase) GetStatus(ctx context.Context, operationID string) (domain.EnrollmentStatusSummary, error) {
	if err := s.Lifetimes.validate(s.Reader != nil); err != nil {
		return domain.EnrollmentStatusSummary{}, err
	}
	if ctx == nil || validateEnrollmentInput(operationID, "operation ID") != nil {
		return domain.EnrollmentStatusSummary{}, fmt.Errorf("enrollment operation ID is invalid")
	}
	return s.Reader.GetStatus(ctx, operationID)
}

// GetInstallationByAgentID returns a secret-free Agent and enrollment credential state.
func (s QueryEnrollmentUseCase) GetInstallationByAgentID(ctx context.Context, agentIDRaw string) (domain.EnrollmentInstallation, error) {
	if err := s.Lifetimes.validate(s.Reader != nil); err != nil {
		return domain.EnrollmentInstallation{}, err
	}
	if ctx == nil {
		return domain.EnrollmentInstallation{}, fmt.Errorf("enrollment Agent ID is invalid")
	}
	agentID, err := domain.ParseAgentID(agentIDRaw)
	if err != nil {
		return domain.EnrollmentInstallation{}, fmt.Errorf("enrollment Agent ID is invalid: %w", err)
	}
	return s.Reader.GetInstallationByAgentID(ctx, agentID.String())
}

// GetActiveInstallationByNode returns the active secret-free Agent enrollment for a Node.
func (s QueryEnrollmentUseCase) GetActiveInstallationByNode(ctx context.Context, nodeID string) (domain.EnrollmentInstallation, error) {
	if err := s.Lifetimes.validate(s.Reader != nil); err != nil {
		return domain.EnrollmentInstallation{}, err
	}
	if ctx == nil || validateEnrollmentInput(nodeID, "Node ID") != nil {
		return domain.EnrollmentInstallation{}, fmt.Errorf("enrollment Node ID is invalid")
	}
	return s.Reader.GetActiveInstallationByNode(ctx, nodeID)
}
