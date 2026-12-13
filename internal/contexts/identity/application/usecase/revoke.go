package usecase

import (
	"context"
	"strings"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// RevokeAgentUseCase idempotently revokes an enrolled Agent's active enrollment
// and credentials in MongoDB, cancels pending invitations for the Node, and then
// terminates any live OpAMP session on that enrollment.
type RevokeAgentUseCase struct {
	Store  port.RevokeAgentStore
	Router port.EnrollmentSessionInvalidator
}

// Execute validates the revocation target, commits DB revocation first, and then
// invalidates live OpAMP sessions for the revoked enrollment.
func (u RevokeAgentUseCase) Execute(ctx context.Context, cmd port.RevokeAgentCommand) error {
	if ctx == nil {
		return domain.ErrEnrollmentConflict
	}
	if u.Store == nil {
		return domain.ErrEnrollmentUnavailable
	}
	if (cmd.AgentID == "") != (cmd.EnrollmentID == "") {
		return domain.ErrEnrollmentConflict
	}
	var parsedAgentID domain.AgentID
	if cmd.AgentID == "" {
		if validateEnrollmentInput(cmd.NodeID, "Node ID") != nil {
			return domain.ErrEnrollmentConflict
		}
	} else {
		var err error
		parsedAgentID, err = domain.ParseAgentID(cmd.AgentID)
		if err != nil {
			return domain.ErrEnrollmentConflict
		}
		if !domain.IsValidUUIDv4(cmd.EnrollmentID) {
			return domain.ErrEnrollmentConflict
		}
		if cmd.NodeID != "" && validateEnrollmentInput(cmd.NodeID, "Node ID") != nil {
			return domain.ErrEnrollmentConflict
		}
	}
	if cmd.Reason != "" && (strings.TrimSpace(cmd.Reason) != cmd.Reason || len(cmd.Reason) > 128) {
		return domain.ErrEnrollmentConflict
	}

	if err := u.Store.RevokeAgent(ctx, cmd); err != nil {
		return err
	}
	if cmd.AgentID != "" && cmd.EnrollmentID != "" && u.Router != nil {
		_ = u.Router.InvalidateEnrollment(ctx, parsedAgentID, cmd.EnrollmentID)
	}
	return nil
}
