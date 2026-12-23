package usecase

import (
	"context"
	"strings"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// ListInstallations returns a canonical, bounded installation page.

func (s QueryEnrollmentUseCase) ListInstallations(ctx context.Context, q port.InstallationListQuery) (port.InstallationPage, error) {
	if q.Limit < 1 || q.Limit > 50 ||
		(q.Status != "" && q.Status != "ACTIVE" && q.Status != "REVOKED") ||
		(q.Connectivity != "" && q.Connectivity != "ONLINE" && q.Connectivity != "OFFLINE") ||
		(q.ConfigState != "" && q.ConfigState != "UNASSIGNED" && q.ConfigState != "PENDING" && q.ConfigState != "CONVERGED" && q.ConfigState != "ERROR") ||
		(q.ManagedBy != "" && q.ManagedBy != "MANUAL" && q.ManagedBy != "POLICY") ||
		(q.After != "" && validateEnrollmentInput(q.After, "cursor") != nil) ||
		(q.NodeID != "" && validateEnrollmentInput(q.NodeID, "node ID") != nil) {
		return port.InstallationPage{}, domain.ErrEnrollmentConflict
	}
	for _, id := range q.SearchNodeIDs {
		if validateEnrollmentInput(id, "search node ID") != nil {
			return port.InstallationPage{}, domain.ErrEnrollmentConflict
		}
	}
	q.Search = strings.TrimSpace(q.Search)
	q.OS = strings.TrimSpace(q.OS)
	q.Env = strings.TrimSpace(q.Env)
	reader, ok := s.Reader.(port.InstallationListReader)
	if !ok {
		return port.InstallationPage{}, domain.ErrEnrollmentUnavailable
	}
	return reader.ListInstallations(ctx, q)
}

// ListInvitations returns bounded secret-free enrollment invitations.
func (s QueryEnrollmentUseCase) ListInvitations(ctx context.Context, q port.InvitationListQuery) (port.InvitationPage, error) {
	if q.Limit < 1 || q.Limit > 50 ||
		(q.Status != "" &&
			q.Status != string(domain.InvitationPending) &&
			q.Status != string(domain.InvitationRedeemed) &&
			q.Status != string(domain.InvitationCancelled) &&
			q.Status != string(domain.InvitationExpired)) ||
		(q.After != "" && validateEnrollmentInput(q.After, "cursor") != nil) ||
		(q.NodeID != "" && validateEnrollmentInput(q.NodeID, "node ID") != nil) {
		return port.InvitationPage{}, domain.ErrEnrollmentConflict
	}
	reader, ok := s.Reader.(port.InvitationListReader)
	if !ok {
		return port.InvitationPage{}, domain.ErrEnrollmentUnavailable
	}
	return reader.ListInvitations(ctx, q)
}
