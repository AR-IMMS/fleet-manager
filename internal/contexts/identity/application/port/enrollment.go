package port

import (
	"context"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// EnrollmentStore persists invitation and exchange operations.
type EnrollmentStore interface {
	CreateInvitation(context.Context, domain.EnrollmentInvitation) (domain.EnrollmentInvitation, error)
	CancelInvitation(context.Context, string, string) error
	Enroll(context.Context, domain.EnrollmentAttempt) (domain.EnrollmentResult, error)
	Recover(context.Context, string, string, string) (domain.EnrollmentResult, error)
}

// EnrollmentReader returns secret-free installation and enrollment state.
type EnrollmentReader interface {
	GetStatus(context.Context, string) (domain.EnrollmentStatus, error)
	GetInstallationByAgentID(context.Context, string) (domain.EnrollmentInstallation, error)
	GetActiveInstallationByNode(context.Context, string) (domain.EnrollmentInstallation, error)
}
