package grpc

import (
	"context"
	"errors"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/domain"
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
	case errors.Is(err, domain.ErrInvalidRequest), errors.Is(err, domain.ErrInvalidDraftYAML), errors.Is(err, domain.ErrUnsupportedUpgradePackage):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.Is(err, domain.ErrOperationNotFound), errors.Is(err, domain.ErrPackageReleaseNotFound):
		return status.Error(codes.NotFound, err.Error())
	case errors.Is(err, domain.ErrAgentOffline),
		errors.Is(err, domain.ErrCapabilityUnsupported),
		errors.Is(err, domain.ErrPreviewFailed),
		errors.Is(err, domain.ErrDiagnosticsFailed),
		errors.Is(err, domain.ErrRestartUnsupported),
		errors.Is(err, domain.ErrRestartCooldown),
		errors.Is(err, domain.ErrIdempotencyConflict):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, domain.ErrSnapshotTimeout):
		return status.Error(codes.DeadlineExceeded, err.Error())
	case errors.Is(err, domain.ErrSnapshotBusy),
		errors.Is(err, domain.ErrPreviewUnavailable),
		errors.Is(err, domain.ErrOperationsStoreUnavailable):
		return status.Error(codes.Unavailable, err.Error())
	default:
		return status.Error(codes.Internal, "internal operations error")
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
