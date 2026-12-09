package grpc

import (
	"context"
	"errors"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
	"github.com/AR-IMMS/fleet-manager/internal/shared/brancherr"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const errorDomain = "fleet.arimms.internal"

func mapError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return status.FromContextError(err).Err()
	}

	var be *brancherr.BranchError
	if errors.As(err, &be) && be != nil {
		code := codes.FailedPrecondition
		if be.Kind == brancherr.KindDeferred {
			code = codes.Unimplemented
		}
		return statusWithErrorInfo(code, be.Message, be.Reason, be.Tag, be.Fallback)
	}

	switch {
	case errors.Is(err, domain.ErrAssignmentNotFound),
		errors.Is(err, domain.ErrRevisionNotFound),
		errors.Is(err, domain.ErrDeploymentNotFound),
		errors.Is(err, domain.ErrDeploymentTargetNotFound),
		errors.Is(err, domain.ErrPolicyNotFound):
		return status.Error(codes.NotFound, err.Error())
	case errors.Is(err, domain.ErrIdempotencyConflict),
		errors.Is(err, domain.ErrPolicyNameConflict):
		return status.Error(codes.AlreadyExists, err.Error())
	case errors.Is(err, domain.ErrInvalidRequest):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.Is(err, domain.ErrAgentOffline),
		errors.Is(err, domain.ErrIncompatibleRuntime),
		errors.Is(err, domain.ErrNoPreviousRevision),
		errors.Is(err, domain.ErrOwnedByManual),
		errors.Is(err, domain.ErrDeploymentOwnershipChanged),
		errors.Is(err, domain.ErrPolicyConflict):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, domain.ErrDeliveryFailed), errors.Is(err, domain.ErrStoreUnavailable):
		return status.Error(codes.Unavailable, err.Error())
	default:
		return status.Error(codes.Internal, "internal rollout error")
	}
}

func statusWithErrorInfo(code codes.Code, msg, reason, branchTag, fallback string) error {
	st := status.New(code, msg)
	meta := map[string]string{"branchTag": branchTag}
	if fallback != "" {
		meta["fallback"] = fallback
	}
	detailed, detailErr := st.WithDetails(&errdetails.ErrorInfo{
		Reason:   reason,
		Domain:   errorDomain,
		Metadata: meta,
	})
	if detailErr != nil {
		return st.Err()
	}
	return detailed.Err()
}
