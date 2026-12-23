package grpc

import (
	"context"
	"errors"
	"strings"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const errorDomain = "fleet.arimms.internal"

func invalidArgument(msg string) error {
	return status.Error(codes.InvalidArgument, msg)
}

func mapError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return status.FromContextError(err).Err()
	}
	var activeErr *domain.ActiveInvitationExistsError
	if errors.As(err, &activeErr) && activeErr != nil {
		st := status.New(codes.FailedPrecondition, activeErr.Error())
		detailed, detailErr := st.WithDetails(&errdetails.ErrorInfo{
			Reason: "ACTIVE_INVITATION_EXISTS",
			Domain: errorDomain,
			Metadata: map[string]string{
				"existing_invitation_id": activeErr.ExistingInvitationID,
				"expires_at":             activeErr.ExpiresAt.UTC().Format("2006-01-02T15:04:05.000Z"),
			},
		})
		if detailErr != nil {
			return st.Err()
		}
		return detailed.Err()
	}
	switch {
	case errors.Is(err, domain.ErrEnrollmentNotFound):
		return status.Error(codes.NotFound, "requested enrollment resource was not found")
	case errors.Is(err, domain.ErrEnrollmentConflict):
		return status.Error(codes.FailedPrecondition, "enrollment operation conflicts with existing state")
	case errors.Is(err, domain.ErrInvitationExpired):
		return status.Error(codes.FailedPrecondition, "enrollment invitation is expired")
	case errors.Is(err, domain.ErrInvitationRejected):
		return status.Error(codes.FailedPrecondition, "enrollment invitation could not be accepted")
	case errors.Is(err, domain.ErrEnrollmentUnavailable), errors.Is(err, domain.ErrIdentityUnavailable):
		return status.Error(codes.Unavailable, "enrollment persistence is temporarily unavailable")
	case strings.Contains(err.Error(), "invalid") || strings.Contains(err.Error(), "required") || strings.Contains(err.Error(), "outside the allowed range"):
		return status.Error(codes.InvalidArgument, "enrollment request is invalid")
	default:
		return status.Error(codes.Internal, "internal enrollment error")
	}
}
