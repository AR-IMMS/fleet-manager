package usecase

import (
	"context"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// ListInstallations returns a canonical, bounded installation page.
func (s QueryEnrollmentUseCase) ListInstallations(ctx context.Context, q port.InstallationListQuery) (port.InstallationPage, error) {
	if q.Limit < 1 || q.Limit > 50 || (q.Status != "" && q.Status != "ACTIVE" && q.Status != "REVOKED") || (q.After != "" && validateEnrollmentInput(q.After, "cursor") != nil) || (q.NodeID != "" && validateEnrollmentInput(q.NodeID, "node ID") != nil) {
		return port.InstallationPage{}, domain.ErrEnrollmentConflict
	}
	reader, ok := s.Reader.(port.InstallationListReader)
	if !ok {
		return port.InstallationPage{}, domain.ErrEnrollmentUnavailable
	}
	return reader.ListInstallations(ctx, q)
}
