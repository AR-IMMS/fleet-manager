package grpc

import (
	"context"
	"strings"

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
	var connectivityFilter string
	if req.Connectivity != nil {
		switch *req.Connectivity {
		case fleetv1.ConnectivityStatus_CONNECTIVITY_STATUS_ONLINE:
			connectivityFilter = "ONLINE"
		case fleetv1.ConnectivityStatus_CONNECTIVITY_STATUS_OFFLINE:
			connectivityFilter = "OFFLINE"
		default:
			return nil, invalidArgument("connectivity filter must be ONLINE or OFFLINE")
		}
	}
	var managedByFilter string
	if req.ManagedBy != nil {
		switch *req.ManagedBy {
		case fleetv1.ManagedByStatus_MANAGED_BY_STATUS_MANUAL:
			managedByFilter = "MANUAL"
		case fleetv1.ManagedByStatus_MANAGED_BY_STATUS_POLICY:
			managedByFilter = "POLICY"
		default:
			return nil, invalidArgument("managed_by filter must be MANUAL or POLICY")
		}
	}
	var configStateFilter string
	if req.ConfigState != nil {
		switch *req.ConfigState {
		case fleetv1.ConfigState_CONFIG_STATE_UNASSIGNED:
			configStateFilter = "UNASSIGNED"
		case fleetv1.ConfigState_CONFIG_STATE_PENDING:
			configStateFilter = "PENDING"
		case fleetv1.ConfigState_CONFIG_STATE_CONVERGED:
			configStateFilter = "CONVERGED"
		case fleetv1.ConfigState_CONFIG_STATE_ERROR:
			configStateFilter = "ERROR"
		default:
			return nil, invalidArgument("config_state filter must be UNASSIGNED, PENDING, CONVERGED, or ERROR")
		}
	}
	search := strings.TrimSpace(req.GetSearch())
	if len(search) > 128 {
		return nil, invalidArgument("search must not exceed 128 characters")
	}
	osFilter := strings.TrimSpace(req.GetOs())
	if len(osFilter) > 64 {
		return nil, invalidArgument("os must not exceed 64 characters")
	}
	envFilter := strings.TrimSpace(req.GetEnv())
	if len(envFilter) > 64 {
		return nil, invalidArgument("env must not exceed 64 characters")
	}
	if len(req.GetSearchNodeIds()) > 100 {
		return nil, invalidArgument("search_node_ids must not exceed 100 entries")
	}
	for _, id := range req.GetSearchNodeIds() {
		if err := validateBoundedID(id, "search_node_ids"); err != nil {
			return nil, invalidArgument(err.Error())
		}
	}

	page, err := h.queries.ListInstallations(ctx, port.InstallationListQuery{
		After:         cursor,
		Limit:         limit,
		NodeID:        nodeID,
		Status:        statusFilter,
		Search:        search,
		Connectivity:  connectivityFilter,
		ConfigState:   configStateFilter,
		OS:            osFilter,
		Env:           envFilter,
		ManagedBy:     managedByFilter,
		SearchNodeIDs: req.GetSearchNodeIds(),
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

// RevokeAgent idempotently revokes an enrolled Agent's active enrollment +
// credentials and/or cancels any pending invitations for the Node.
func (h *Handler) RevokeAgent(ctx context.Context, req *fleetv1.RevokeAgentRequest) (*fleetv1.RevokeAgentResponse, error) {
	if req == nil {
		return nil, invalidArgument("request is required")
	}
	if _, ok := grpcapi.CorePrincipalFromContext(ctx); !ok {
		return nil, status.Error(codes.Unauthenticated, "core service identity is required")
	}

	agentIDRaw := req.GetAgentId()
	enrollmentID := req.GetEnrollmentId()
	nodeID := req.GetNodeId()
	reason := req.GetReason()

	if (agentIDRaw == "") != (enrollmentID == "") {
		return nil, invalidArgument("agent_id and enrollment_id must both be provided or both be empty")
	}

	var agentID string
	if agentIDRaw == "" {
		if err := validateBoundedID(nodeID, "node_id"); err != nil {
			return nil, invalidArgument(err.Error())
		}
	} else {
		parsedAgent, err := validateAgentID(agentIDRaw)
		if err != nil {
			return nil, invalidArgument(err.Error())
		}
		if !domain.IsValidUUIDv4(enrollmentID) {
			return nil, invalidArgument("enrollment_id is invalid")
		}
		if nodeID != "" {
			if err := validateBoundedID(nodeID, "node_id"); err != nil {
				return nil, invalidArgument(err.Error())
			}
		}
		agentID = parsedAgent.String()
	}

	if reason != "" && (len(reason) > 128 || strings.TrimSpace(reason) != reason) {
		return nil, invalidArgument("reason is invalid")
	}

	if err := h.revoke.Execute(ctx, port.RevokeAgentCommand{
		AgentID:      agentID,
		EnrollmentID: enrollmentID,
		NodeID:       nodeID,
		Reason:       reason,
	}); err != nil {
		return nil, mapError(err)
	}
	return &fleetv1.RevokeAgentResponse{}, nil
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
		GeneratedAt: timestamppb.New(summary.GeneratedAt),
		Lifecycle: &fleetv1.LifecycleSummary{
			TotalAgents:          summary.Lifecycle.TotalAgents,
			ActiveNodes:          summary.Lifecycle.ActiveNodes,
			RecentlyEnrolled_24H: summary.Lifecycle.RecentlyEnrolled24h,
			ByTrustStatus: &fleetv1.TrustStatusCounts{
				Active:  summary.Lifecycle.ByTrustStatus.Active,
				Revoked: summary.Lifecycle.ByTrustStatus.Revoked,
			},
			PendingInvitations: summary.Lifecycle.PendingInvitations,
		},
		Connectivity: &fleetv1.ConnectivitySummary{
			ByStatus: &fleetv1.ConnectivityStatusCounts{
				Online:  summary.Connectivity.ByStatus.Online,
				Offline: summary.Connectivity.ByStatus.Offline,
			},
			OnlineRate: summary.Connectivity.OnlineRate,
			Stale_24H:  summary.Connectivity.Stale24h,
		},
		Configuration: &fleetv1.ConfigurationSummary{
			ByState: &fleetv1.ConfigStateCounts{
				Converged:  summary.Configuration.ByState.Converged,
				Pending:    summary.Configuration.ByState.Pending,
				Error:      summary.Configuration.ByState.Error,
				Unassigned: summary.Configuration.ByState.Unassigned,
			},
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
	switch item.Connectivity {
	case "ONLINE":
		c := fleetv1.ConnectivityStatus_CONNECTIVITY_STATUS_ONLINE
		view.Connectivity = &c
	case "OFFLINE":
		c := fleetv1.ConnectivityStatus_CONNECTIVITY_STATUS_OFFLINE
		view.Connectivity = &c
	}
	if item.OS != "" {
		v := item.OS
		view.Os = &v
	}
	if item.Env != "" {
		v := item.Env
		view.Env = &v
	}
	if item.Hostname != "" {
		v := item.Hostname
		view.Hostname = &v
	}
	if item.PrimaryIP != "" {
		v := item.PrimaryIP
		view.PrimaryIp = &v
	}
	switch item.ManagedBy {
	case "MANUAL":
		m := fleetv1.ManagedByStatus_MANAGED_BY_STATUS_MANUAL
		view.ManagedBy = &m
	case "POLICY":
		m := fleetv1.ManagedByStatus_MANAGED_BY_STATUS_POLICY
		view.ManagedBy = &m
	}
	if item.LastSeenAt != nil && !item.LastSeenAt.IsZero() {
		view.LastSeenAt = timestamppb.New(item.LastSeenAt.UTC())
	}
	switch item.ConfigState {
	case "UNASSIGNED":
		cs := fleetv1.ConfigState_CONFIG_STATE_UNASSIGNED
		view.ConfigState = &cs
	case "PENDING":
		cs := fleetv1.ConfigState_CONFIG_STATE_PENDING
		view.ConfigState = &cs
	case "CONVERGED":
		cs := fleetv1.ConfigState_CONFIG_STATE_CONVERGED
		view.ConfigState = &cs
	case "ERROR":
		cs := fleetv1.ConfigState_CONFIG_STATE_ERROR
		view.ConfigState = &cs
	}
	if item.CollectorVersion != "" {
		v := item.CollectorVersion
		view.CollectorVersion = &v
	}
	if item.StartedAt != nil && !item.StartedAt.IsZero() {
		view.StartedAt = timestamppb.New(item.StartedAt.UTC())
	}
	if item.OSVersion != "" {
		v := item.OSVersion
		view.OsVersion = &v
	}
	if item.ManagedBy == "POLICY" && item.PolicyID != "" {
		view.Policy = &fleetv1.AgentPolicyRef{
			Id:   item.PolicyID,
			Name: item.PolicyName,
		}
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
