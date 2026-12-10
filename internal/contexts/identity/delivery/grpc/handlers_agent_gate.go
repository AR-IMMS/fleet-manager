package grpc

import (
	"context"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	fleetv1 "github.com/AR-IMMS/fleet-manager/internal/gen/fleet/v1"
	"github.com/AR-IMMS/fleet-manager/internal/platform/grpcapi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// GetAgent returns the registered Agent and its representative enrollment.
func (h *Handler) GetAgent(ctx context.Context, req *fleetv1.GetAgentRequest) (*fleetv1.GetAgentResponse, error) {
	if req == nil {
		return nil, invalidArgument("request is required")
	}
	if _, ok := grpcapi.CorePrincipalFromContext(ctx); !ok {
		return nil, status.Error(codes.Unauthenticated, "core service identity is required")
	}
	agentID, err := validateAgentID(req.GetAgentId())
	if err != nil {
		return nil, invalidArgument(err.Error())
	}
	item, err := h.queries.GetInstallationByAgentID(ctx, agentID.String())
	if err != nil {
		return nil, mapError(err)
	}
	view, err := toAgentView(item)
	if err != nil {
		return nil, mapError(err)
	}
	return &fleetv1.GetAgentResponse{Agent: view}, nil
}

// ListAgents returns one representative per registered Agent in ascending agent_id order.
func (h *Handler) ListAgents(ctx context.Context, req *fleetv1.ListAgentsRequest) (*fleetv1.ListAgentsResponse, error) {
	if req == nil {
		return nil, invalidArgument("request is required")
	}
	if _, ok := grpcapi.CorePrincipalFromContext(ctx); !ok {
		return nil, status.Error(codes.Unauthenticated, "core service identity is required")
	}
	var cursor string
	if req.Cursor != nil {
		parsedCursor, err := validateAgentID(*req.Cursor)
		if err != nil {
			return nil, invalidArgument("cursor is invalid")
		}
		cursor = parsedCursor.String()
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
	var statusFilter string
	if req.TrustStatus != nil {
		switch *req.TrustStatus {
		case fleetv1.TrustStatus_TRUST_STATUS_ACTIVE:
			statusFilter = string(domain.EnrollmentActive)
		case fleetv1.TrustStatus_TRUST_STATUS_REVOKED:
			statusFilter = string(domain.EnrollmentRevoked)
		default:
			return nil, invalidArgument("trust_status filter must be ACTIVE or REVOKED")
		}
	}

	page, err := h.queries.ListInstallations(ctx, port.InstallationListQuery{
		After:  cursor,
		Limit:  limit,
		NodeID: nodeID,
		Status: statusFilter,
	})
	if err != nil {
		return nil, mapError(err)
	}
	items := make([]*fleetv1.AgentView, 0, len(page.Items))
	for _, item := range page.Items {
		view, viewErr := toAgentView(item)
		if viewErr != nil {
			return nil, mapError(viewErr)
		}
		items = append(items, view)
	}
	resp := &fleetv1.ListAgentsResponse{Items: items}
	if page.NextCursor != "" {
		next := page.NextCursor
		resp.NextCursor = &next
	}
	return resp, nil
}

// GetActiveAgentByNode resolves the sole active enrollment associated with a Node.
func (h *Handler) GetActiveAgentByNode(ctx context.Context, req *fleetv1.GetActiveAgentByNodeRequest) (*fleetv1.GetActiveAgentByNodeResponse, error) {
	if req == nil {
		return nil, invalidArgument("request is required")
	}
	if _, ok := grpcapi.CorePrincipalFromContext(ctx); !ok {
		return nil, status.Error(codes.Unauthenticated, "core service identity is required")
	}
	if err := validateBoundedID(req.GetNodeId(), "node_id"); err != nil {
		return nil, invalidArgument(err.Error())
	}
	item, err := h.queries.GetActiveInstallationByNode(ctx, req.GetNodeId())
	if err != nil {
		return nil, mapError(err)
	}
	view, err := toAgentView(item)
	if err != nil {
		return nil, mapError(err)
	}
	if view.TrustStatus != fleetv1.TrustStatus_TRUST_STATUS_ACTIVE || view.GetNodeId() != req.GetNodeId() || view.GetEnrollmentId() == "" {
		return nil, status.Error(codes.FailedPrecondition, "active Node lookup returned inconsistent state")
	}
	return &fleetv1.GetActiveAgentByNodeResponse{Agent: view}, nil
}

// CloseEnrollmentGate fences invitations/exchanges and returns the original gate snapshot.
func (h *Handler) CloseEnrollmentGate(ctx context.Context, req *fleetv1.CloseEnrollmentGateRequest) (*fleetv1.CloseEnrollmentGateResponse, error) {
	if req == nil {
		return nil, invalidArgument("request is required")
	}
	if _, ok := grpcapi.CorePrincipalFromContext(ctx); !ok {
		return nil, status.Error(codes.Unauthenticated, "core service identity is required")
	}
	if err := validateBoundedID(req.GetNodeId(), "node_id"); err != nil {
		return nil, invalidArgument(err.Error())
	}
	if err := validateBoundedID(req.GetOperationId(), "operation_id"); err != nil {
		return nil, invalidArgument(err.Error())
	}
	transition, err := h.gate.Close(ctx, req.GetNodeId(), req.GetOperationId())
	if err != nil {
		return nil, mapError(err)
	}
	if err := validateGateVersion(transition.Version); err != nil {
		return nil, status.Error(codes.FailedPrecondition, "gate version exceeds safe range")
	}
	prevState, err := mapGateState(transition.PreviousState)
	if err != nil {
		return nil, mapError(err)
	}
	if (transition.ActiveInstallationID == "") != (transition.ActiveBindingID == "") {
		return nil, status.Error(codes.FailedPrecondition, "inconsistent active enrollment snapshot")
	}
	resp := &fleetv1.CloseEnrollmentGateResponse{
		NodeId:        transition.NodeID,
		OperationId:   transition.OperationID,
		GateVersion:   transition.Version,
		PreviousState: prevState,
	}
	if transition.ActiveBindingID != "" {
		resp.ActiveEnrollment = &fleetv1.ActiveEnrollment{
			AgentId:      transition.ActiveInstallationID,
			EnrollmentId: transition.ActiveBindingID,
		}
	}
	return resp, nil
}

// CompleteEnrollmentGate releases matching gate ownership to the caller-requested state.
func (h *Handler) CompleteEnrollmentGate(ctx context.Context, req *fleetv1.CompleteEnrollmentGateRequest) (*fleetv1.CompleteEnrollmentGateResponse, error) {
	if req == nil {
		return nil, invalidArgument("request is required")
	}
	if _, ok := grpcapi.CorePrincipalFromContext(ctx); !ok {
		return nil, status.Error(codes.Unauthenticated, "core service identity is required")
	}
	if err := validateBoundedID(req.GetNodeId(), "node_id"); err != nil {
		return nil, invalidArgument(err.Error())
	}
	if err := validateBoundedID(req.GetOperationId(), "operation_id"); err != nil {
		return nil, invalidArgument(err.Error())
	}
	if err := validateGateVersion(req.GetGateVersion()); err != nil {
		return nil, invalidArgument(err.Error())
	}
	var targetState domain.EnrollmentGateStatus
	switch req.GetState() {
	case fleetv1.GateState_GATE_STATE_OPEN:
		targetState = domain.EnrollmentGateOpen
	case fleetv1.GateState_GATE_STATE_CLOSED:
		targetState = domain.EnrollmentGateClosed
	default:
		return nil, invalidArgument("state must be OPEN or CLOSED")
	}
	if err := h.gate.Complete(ctx, req.GetNodeId(), req.GetOperationId(), req.GetGateVersion(), targetState); err != nil {
		return nil, mapError(err)
	}
	return &fleetv1.CompleteEnrollmentGateResponse{}, nil
}

// GetInventorySummary returns aggregated Fleet-managed Agent inventory metrics.
func (h *Handler) GetInventorySummary(ctx context.Context, req *fleetv1.GetInventorySummaryRequest) (*fleetv1.GetInventorySummaryResponse, error) {
	if req == nil {
		return nil, invalidArgument("request is required")
	}
	if _, ok := grpcapi.CorePrincipalFromContext(ctx); !ok {
		return nil, status.Error(codes.Unauthenticated, "core service identity is required")
	}
	summary, err := h.summary.Execute(ctx)
	if err != nil {
		return nil, mapError(err)
	}
	return &fleetv1.GetInventorySummaryResponse{
		GeneratedAt:                     timestamppb.New(summary.GeneratedAt),
		TotalAgents:                     summary.TotalAgents,
		ActiveNodes:                     summary.ActiveNodes,
		OnlineActiveAgents:              summary.OnlineActiveAgents,
		OfflineActiveAgents:             summary.OfflineActiveAgents,
		UnknownConnectivityActiveAgents: summary.UnknownConnectivityActiveAgents,
		StaleAgents_24H:                 summary.StaleAgents24h,
		RecentlyEnrolled_24H:            summary.RecentlyEnrolled24h,
		ByStatus: &fleetv1.TrustStatusCounts{
			Active:  summary.ByStatus.Active,
			Revoked: summary.ByStatus.Revoked,
			Unknown: summary.ByStatus.Unknown,
		},
		ByConfigState: &fleetv1.ConfigStateCounts{
			Effective:       summary.ByConfigState.Effective,
			InProgress:      summary.ByConfigState.InProgress,
			Failed:          summary.ByConfigState.Failed,
			DriftOrConflict: summary.ByConfigState.DriftOrConflict,
			Unassigned:      summary.ByConfigState.Unassigned,
		},
	}, nil
}

func toAgentView(item domain.EnrollmentInstallation) (*fleetv1.AgentView, error) {
	trust, err := mapTrustStatus(item.Status)
	if err != nil {
		return nil, err
	}
	view := &fleetv1.AgentView{
		AgentId:     item.InstallationID,
		TrustStatus: trust,
	}
	if trust == fleetv1.TrustStatus_TRUST_STATUS_UNKNOWN {
		return view, nil
	}
	if item.EnrollmentID == "" {
		return nil, domain.ErrEnrollmentConflict
	}
	enrollmentID := item.EnrollmentID
	view.EnrollmentId = &enrollmentID
	if item.NodeID != "" {
		nodeID := item.NodeID
		view.NodeId = &nodeID
	}
	return view, nil
}
