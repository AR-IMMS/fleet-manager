package grpc

import (
	"context"
	"fmt"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
	fleetrolloutv1 "github.com/AR-IMMS/fleet-manager/internal/gen/fleet/rollout/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// CreatePolicy creates an exact-match Policy and reconciles matching non-MANUAL Agents.
func (h *Handler) CreatePolicy(ctx context.Context, req *fleetrolloutv1.CreatePolicyRequest) (*fleetrolloutv1.CreatePolicyResponse, error) {
	if req == nil {
		return nil, mapError(fmt.Errorf("%w: request is required", domain.ErrInvalidRequest))
	}
	caller, err := requireCallerContext(ctx, req.GetIdempotencyKey())
	if err != nil {
		return nil, err
	}
	res, err := h.policies.Create(ctx, usecase.CreatePolicyRequest{
		Name:              req.GetName(),
		Selector:          req.GetSelector(),
		DesiredRevisionID: req.GetDesiredRevisionId(),
		Enabled:           req.GetEnabled(),
		ActorID:           caller.ActorID,
		SelectorCEL:       req.GetSelectorCel(),
		Priority:          req.GetPriority(),
		RemediationScript: req.GetRemediationScript(),
	})
	if err != nil {
		return nil, mapError(err)
	}
	return &fleetrolloutv1.CreatePolicyResponse{
		Policy:                 toProtoPolicy(res.Policy),
		MatchedAgents:          res.MatchedAgents,
		OverriddenWarnings:     toProtoPolicyWarnings(res.OverriddenWarnings),
		OverriddenManualAgents: res.OverriddenManualAgents,
	}, nil
}

// ListPolicies returns cursor-paginated Policies with live matched/conflict/manual counts.
func (h *Handler) ListPolicies(ctx context.Context, req *fleetrolloutv1.ListPoliciesRequest) (*fleetrolloutv1.ListPoliciesResponse, error) {
	if req == nil {
		req = &fleetrolloutv1.ListPoliciesRequest{}
	}
	query := port.PolicyListQuery{
		Cursor: req.GetCursor(),
		Limit:  int(req.GetLimit()),
	}
	if req.Enabled != nil {
		query.HasEnabled = true
		query.Enabled = req.GetEnabled()
	}
	page, err := h.policies.List(ctx, query)
	if err != nil {
		return nil, mapError(err)
	}
	items := make([]*fleetrolloutv1.PolicySummaryItem, 0, len(page.Items))
	for _, it := range page.Items {
		items = append(items, &fleetrolloutv1.PolicySummaryItem{
			Policy:                 toProtoPolicy(it.Policy),
			MatchedCount:           uint32(it.MatchedCount),
			OverriddenWarningCount: uint32(it.OverriddenWarningCount),
			OverriddenManualCount:  uint32(it.OverriddenManualCount),
		})
	}
	return &fleetrolloutv1.ListPoliciesResponse{
		Items:      items,
		NextCursor: page.NextCursor,
	}, nil
}

// GetPolicy fetches one Policy and its live matched/conflict/overridden-manual breakdown.
func (h *Handler) GetPolicy(ctx context.Context, req *fleetrolloutv1.GetPolicyRequest) (*fleetrolloutv1.GetPolicyResponse, error) {
	if req == nil {
		return nil, mapError(fmt.Errorf("%w: request is required", domain.ErrInvalidRequest))
	}
	res, err := h.policies.Get(ctx, req.GetPolicyId())
	if err != nil {
		return nil, mapError(err)
	}
	return &fleetrolloutv1.GetPolicyResponse{
		Policy:                 toProtoPolicy(res.Policy),
		MatchedAgents:          res.MatchedAgents,
		OverriddenWarnings:     toProtoPolicyWarnings(res.OverriddenWarnings),
		OverriddenManualAgents: res.OverriddenManualAgents,
	}, nil
}

// UpdatePolicy updates Policy fields and re-evaluates matched Agents.
func (h *Handler) UpdatePolicy(ctx context.Context, req *fleetrolloutv1.UpdatePolicyRequest) (*fleetrolloutv1.UpdatePolicyResponse, error) {
	if req == nil {
		return nil, mapError(fmt.Errorf("%w: request is required", domain.ErrInvalidRequest))
	}
	caller, err := requireCallerContext(ctx, "")
	if err != nil {
		return nil, err
	}
	ucReq := usecase.UpdatePolicyRequest{
		PolicyID:          req.GetPolicyId(),
		Name:              req.GetName(),
		Selector:          req.GetSelector(),
		ClearSelector:     req.GetClearSelector(),
		DesiredRevisionID: req.GetDesiredRevisionId(),
		ActorID:           caller.ActorID,
		SelectorCEL:       req.GetSelectorCel(),
		ClearSelectorCEL:  req.GetClearSelectorCel(),
		HasPriority:       req.GetHasPriority(),
		Priority:          req.GetPriority(),
		RemediationScript: req.GetRemediationScript(),
	}
	if req.Enabled != nil {
		ucReq.HasEnabled = true
		ucReq.Enabled = req.GetEnabled()
	}
	res, err := h.policies.Update(ctx, ucReq)
	if err != nil {
		return nil, mapError(err)
	}
	return &fleetrolloutv1.UpdatePolicyResponse{
		Policy:                 toProtoPolicy(res.Policy),
		MatchedAgents:          res.MatchedAgents,
		OverriddenWarnings:     toProtoPolicyWarnings(res.OverriddenWarnings),
		OverriddenManualAgents: res.OverriddenManualAgents,
	}, nil
}

// DeletePolicy deletes a Policy without mutating running Collector configs.
func (h *Handler) DeletePolicy(ctx context.Context, req *fleetrolloutv1.DeletePolicyRequest) (*fleetrolloutv1.DeletePolicyResponse, error) {
	if req == nil {
		return nil, mapError(fmt.Errorf("%w: request is required", domain.ErrInvalidRequest))
	}
	caller, err := requireCallerContext(ctx, "")
	if err != nil {
		return nil, err
	}
	if err := h.policies.Delete(ctx, req.GetPolicyId(), caller.ActorID); err != nil {
		return nil, mapError(err)
	}
	return &fleetrolloutv1.DeletePolicyResponse{}, nil
}

func toProtoPolicyWarnings(warnings []domain.PolicyOverrideWarning) []*fleetrolloutv1.PolicyOverrideWarning {
	if len(warnings) == 0 {
		return nil
	}
	out := make([]*fleetrolloutv1.PolicyOverrideWarning, 0, len(warnings))
	for _, w := range warnings {
		out = append(out, &fleetrolloutv1.PolicyOverrideWarning{
			AgentId:           w.AgentID,
			WinningPolicyId:   w.WinningPolicyID,
			WinningPolicyName: w.WinningPolicyName,
		})
	}
	return out
}

func toProtoPolicy(p domain.Policy) *fleetrolloutv1.Policy {
	return &fleetrolloutv1.Policy{
		PolicyId:          p.PolicyID,
		Name:              p.Name,
		Selector:          p.Selector,
		DesiredRevisionId: p.DesiredRevisionID,
		Enabled:           p.Enabled,
		CreatedBy:         p.CreatedBy,
		CreatedAt:         timestamppb.New(p.CreatedAt),
		UpdatedAt:         timestamppb.New(p.UpdatedAt),
		SelectorCel:       p.SelectorCEL,
		Priority:          p.Priority,
	}
}
