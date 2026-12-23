package port

import (
	"context"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// InstallationListQuery pages canonical representatives, not credential rows.
type InstallationListQuery struct {
	After         string
	Limit         int
	NodeID        string
	Status        string
	Search        string
	Connectivity  string
	ConfigState   string
	OS            string
	Env           string
	ManagedBy     string
	SearchNodeIDs []string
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

// InvitationListQuery pages secret-free enrollment invitations.
type InvitationListQuery struct {
	After         string
	Limit         int
	Status        string
	NodeID        string
	TargetAgentID string
}

// InvitationPage contains secret-free invitation summaries with a stable cursor.
type InvitationPage struct {
	Items      []domain.EnrollmentInvitationSummary
	NextCursor string
}

// InvitationListReader provides a bounded secret-free invitation query.
type InvitationListReader interface {
	ListInvitations(context.Context, InvitationListQuery) (InvitationPage, error)
}
