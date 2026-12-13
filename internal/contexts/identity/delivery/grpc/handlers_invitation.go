package grpc

import (
	"context"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
	fleetv1 "github.com/AR-IMMS/fleet-manager/internal/gen/fleet/v1"
	"github.com/AR-IMMS/fleet-manager/internal/platform/grpcapi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// CreateInvitation creates or replays a pending invitation for Core over mTLS.
func (h *Handler) CreateInvitation(ctx context.Context, req *fleetv1.CreateInvitationRequest) (*fleetv1.CreateInvitationResponse, error) {
	if req == nil {
		return nil, invalidArgument("request is required")
	}
	corePrincipalID, ok := grpcapi.CorePrincipalFromContext(ctx)
	if !ok {
		return nil, status.Error(codes.Unauthenticated, "core service identity is required")
	}
	if err := validateBoundedID(req.GetNodeId(), "node_id"); err != nil {
		return nil, invalidArgument(err.Error())
	}
	if err := validateActorID(req.GetActorId()); err != nil {
		return nil, invalidArgument(err.Error())
	}
	if err := validateIdempotencyKey(req.GetIdempotencyKey()); err != nil {
		return nil, invalidArgument(err.Error())
	}

	var requestedTTL time.Duration
	if req.RequestedTtlSeconds != nil {
		secs := *req.RequestedTtlSeconds
		if secs < 60 || secs > 86400 {
			return nil, invalidArgument("requested_ttl_seconds must be between 60 and 86400")
		}
		requestedTTL = time.Duration(secs) * time.Second
	}

	var targetAgentID string
	if req.TargetAgentId != nil {
		parsedTarget, err := validateAgentID(*req.TargetAgentId)
		if err != nil {
			return nil, invalidArgument(err.Error())
		}
		targetAgentID = parsedTarget.String()
	}

	result, err := h.create.Execute(ctx, usecase.CreateInvitationCommand{
		CorePrincipalID: corePrincipalID,
		IdempotencyKey:  req.GetIdempotencyKey(),
		ActorID:         req.GetActorId(),
		NodeID:          req.GetNodeId(),
		TargetAgentID:   targetAgentID,
		RequestedTTL:    requestedTTL,
	})
	if err != nil {
		return nil, mapError(err)
	}
	mappedStatus, err := mapOperationStatus(string(result.Status))
	if err != nil {
		return nil, mapError(err)
	}
	return &fleetv1.CreateInvitationResponse{
		InvitationId:    result.InvitationID,
		NodeId:          result.NodeID,
		Status:          mappedStatus,
		InvitationToken: result.Secret,
		ExpiresAt:       timestamppb.New(result.ExpiresAt.UTC()),
	}, nil
}

// CancelInvitation invalidates a pending invitation without revoking active enrollments.
func (h *Handler) CancelInvitation(ctx context.Context, req *fleetv1.CancelInvitationRequest) (*fleetv1.CancelInvitationResponse, error) {
	if req == nil {
		return nil, invalidArgument("request is required")
	}
	if _, ok := grpcapi.CorePrincipalFromContext(ctx); !ok {
		return nil, status.Error(codes.Unauthenticated, "core service identity is required")
	}
	if err := validateBoundedID(req.GetInvitationId(), "invitation_id"); err != nil {
		return nil, invalidArgument(err.Error())
	}
	if err := h.cancel.Execute(ctx, req.GetInvitationId()); err != nil {
		return nil, mapError(err)
	}
	return &fleetv1.CancelInvitationResponse{}, nil
}
