package port

import (
	"context"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// InstallationListQuery pages canonical representatives, not credential rows.
type InstallationListQuery struct {
	After  string
	Limit  int
	NodeID string
	Status string
}

// InstallationPage contains one representative per installation, with a stable cursor.
type InstallationPage struct {
	Items      []domain.EnrollmentInstallation
	NextCursor string
}

// InstallationListReader provides a bounded secret-free registry query.
type InstallationListReader interface {
	ListInstallations(context.Context, InstallationListQuery) (InstallationPage, error)
}
