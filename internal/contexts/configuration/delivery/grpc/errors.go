package grpc

import (
	"context"
	"errors"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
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

	var valErr *usecase.ValidationError
	if errors.As(err, &valErr) {
		return status.Error(codes.InvalidArgument, valErr.Error())
	}

	switch {
	case errors.Is(err, domain.ErrConfigurationNotFound):
		return status.Error(codes.NotFound, "configuration not found")
	case errors.Is(err, domain.ErrConfigurationNameConflict):
		return statusWithReason(codes.AlreadyExists, "configuration name already exists", "CONFIGURATION_NAME_ALREADY_EXISTS")
	case errors.Is(err, domain.ErrRevisionNotFound):
		return status.Error(codes.NotFound, "configuration revision not found")
	case errors.Is(err, domain.ErrTemplateNotFound):
		return status.Error(codes.NotFound, "configuration integration template not found")
	case errors.Is(err, domain.ErrTemplateBundleConflict):
		return statusWithReason(codes.InvalidArgument, err.Error(), "TEMPLATE_BUNDLE_CONFLICT")
	case errors.Is(err, domain.ErrPlatformComponentIncompatible):
		return statusWithReason(codes.InvalidArgument, err.Error(), "PLATFORM_COMPONENT_INCOMPATIBLE")
	case errors.Is(err, domain.ErrUnsupportedConfmapScheme):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.Is(err, domain.ErrInvalidRequest), errors.Is(err, domain.ErrInvalidConfig):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.Is(err, domain.ErrValidatorUnavailable), errors.Is(err, domain.ErrStoreUnavailable):
		return status.Error(codes.Unavailable, "configuration service dependency unavailable")
	default:
		return status.Error(codes.Internal, "internal configuration error")
	}
}

func statusWithReason(code codes.Code, msg, reason string) error {
	st := status.New(code, msg)
	detailed, detailErr := st.WithDetails(&errdetails.ErrorInfo{
		Reason: reason,
		Domain: errorDomain,
	})
	if detailErr != nil {
		return st.Err()
	}
	return detailed.Err()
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
