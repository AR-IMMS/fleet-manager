package grpc

import (
	"context"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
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

// ListInvitations returns bounded secret-free enrollment invitations for Core.
func (h *Handler) ListInvitations(ctx context.Context, req *fleetv1.ListInvitationsRequest) (*fleetv1.ListInvitationsResponse, error) {
	if req == nil {
		return nil, invalidArgument("request is required")
	}
	if _, ok := grpcapi.CorePrincipalFromContext(ctx); !ok {
		return nil, status.Error(codes.Unauthenticated, "core service identity is required")
	}
	var cursor string
	if req.Cursor != nil {
		if err := validateBoundedID(*req.Cursor, "cursor"); err != nil {
			return nil, invalidArgument(err.Error())
		}
		cursor = *req.Cursor
	}
	limit := 20
	if req.Limit != nil {
		if *req.Limit < 1 || *req.Limit > 50 {
			return nil, invalidArgument("limit must be between 1 and 50")
		}
		limit = int(*req.Limit)
	}
	var nodeID string
	if req.NodeId != nil {
		if err := validateBoundedID(*req.NodeId, "node_id"); err != nil {
			return nil, invalidArgument(err.Error())
		}
		nodeID = *req.NodeId
	}
	var targetAgentID string
	if req.TargetAgentId != nil {
		parsedTarget, err := validateAgentID(*req.TargetAgentId)
		if err != nil {
			return nil, invalidArgument(err.Error())
		}
		targetAgentID = parsedTarget.String()
	}
	var statusFilter string
	if req.Status != nil {
		switch *req.Status {
		case fleetv1.EnrollmentOperationStatus_ENROLLMENT_OPERATION_STATUS_PENDING:
			statusFilter = string(domain.InvitationPending)
		case fleetv1.EnrollmentOperationStatus_ENROLLMENT_OPERATION_STATUS_EXCHANGED:
			statusFilter = string(domain.InvitationRedeemed)
		case fleetv1.EnrollmentOperationStatus_ENROLLMENT_OPERATION_STATUS_CANCELLED:
			statusFilter = string(domain.InvitationCancelled)
		case fleetv1.EnrollmentOperationStatus_ENROLLMENT_OPERATION_STATUS_EXPIRED:
			statusFilter = string(domain.InvitationExpired)
		default:
			return nil, invalidArgument("status filter must be PENDING, EXCHANGED, CANCELLED, or EXPIRED")
		}
	}

	page, err := h.queries.ListInvitations(ctx, port.InvitationListQuery{
		After:         cursor,
		Limit:         limit,
		Status:        statusFilter,
		NodeID:        nodeID,
		TargetAgentID: targetAgentID,
	})
	if err != nil {
		return nil, mapError(err)
	}
	items := make([]*fleetv1.InvitationSummary, 0, len(page.Items))
	for _, item := range page.Items {
		mappedStatus, mapErr := mapOperationStatus(string(item.Status))
		if mapErr != nil {
			return nil, mapError(mapErr)
		}
		summary := &fleetv1.InvitationSummary{
			InvitationId: item.InvitationID,
			NodeId:       item.NodeID,
			Status:       mappedStatus,
			ExpiresAt:    timestamppb.New(item.ExpiresAt.UTC()),
			CreatedBy:    item.CreatedBy,
		}
		if item.TargetAgentID != "" {
			v := item.TargetAgentID
			summary.TargetAgentId = &v
		}
		if item.AgentID != "" {
			v := item.AgentID
			summary.AgentId = &v
		}
		if item.EnrollmentID != "" {
			v := item.EnrollmentID
			summary.EnrollmentId = &v
		}
		if !item.CreatedAt.IsZero() {
			summary.CreatedAt = timestamppb.New(item.CreatedAt.UTC())
		}
		items = append(items, summary)
	}
	resp := &fleetv1.ListInvitationsResponse{Items: items}
	if page.NextCursor != "" {
		next := page.NextCursor
		resp.NextCursor = &next
	}
	return resp, nil
}
