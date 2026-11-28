package usecase

import (
	"context"
	"fmt"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// QueryEnrollmentUseCase coordinates secret-free enrollment queries.
type QueryEnrollmentUseCase struct {
	Reader    port.EnrollmentReader
	Lifetimes EnrollmentLifetimes
}

// GetStatus returns the secret-free state Core needs to reconcile its own lifecycle journal.
func (s QueryEnrollmentUseCase) GetStatus(ctx context.Context, operationID string) (domain.EnrollmentStatus, error) {
	if err := s.Lifetimes.validate(s.Reader != nil); err != nil {
		return domain.EnrollmentStatus{}, err
	}
	if ctx == nil || validateEnrollmentInput(operationID, "operation ID") != nil {
		return domain.EnrollmentStatus{}, fmt.Errorf("enrollment operation ID is invalid")
	}
	return s.Reader.GetStatus(ctx, operationID)
}

// GetInstallationByAgentID returns a secret-free installation and credential state.
func (s QueryEnrollmentUseCase) GetInstallationByAgentID(ctx context.Context, agentID string) (domain.EnrollmentInstallation, error) {
	if err := s.Lifetimes.validate(s.Reader != nil); err != nil {
		return domain.EnrollmentInstallation{}, err
	}
	if ctx == nil || validateEnrollmentInput(agentID, "Agent ID") != nil {
		return domain.EnrollmentInstallation{}, fmt.Errorf("enrollment Agent ID is invalid")
	}
	return s.Reader.GetInstallationByAgentID(ctx, agentID)
}

// GetActiveInstallationByNode returns the active secret-free installation for a Node.
func (s QueryEnrollmentUseCase) GetActiveInstallationByNode(ctx context.Context, nodeID string) (domain.EnrollmentInstallation, error) {
	if err := s.Lifetimes.validate(s.Reader != nil); err != nil {
		return domain.EnrollmentInstallation{}, err
	}
	if ctx == nil || validateEnrollmentInput(nodeID, "Node ID") != nil {
		return domain.EnrollmentInstallation{}, fmt.Errorf("enrollment Node ID is invalid")
	}
	return s.Reader.GetActiveInstallationByNode(ctx, nodeID)
}
