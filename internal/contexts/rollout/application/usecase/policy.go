package usecase

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
)

// CreatePolicyRequest creates an exact-match Policy entity.
type CreatePolicyRequest struct {
	Name              string
	Selector          map[string]string
	DesiredRevisionID string
	Enabled           bool
	ActorID           string
	SelectorCEL       string
	Priority          int32
	RemediationScript string
}

// UpdatePolicyRequest modifies an existing Policy entity.
type UpdatePolicyRequest struct {
	PolicyID          string
	Name              string
	Selector          map[string]string
	ClearSelector     bool
	DesiredRevisionID string
	HasEnabled        bool
	Enabled           bool
	ActorID           string
	SelectorCEL       string
	Priority          int32
	RemediationScript string
}

// PolicyEvaluationSummary captures live Policy matching counts/IDs.
type PolicyEvaluationSummary struct {
	Policy                 domain.Policy
	MatchedAgents          []string
	ConflictAgents         []string
	OverriddenManualAgents []string
}

// PolicySummaryEntry provides counts per Policy for ListPolicies.
type PolicySummaryEntry struct {
	Policy                domain.Policy
	MatchedCount          int
	ConflictCount         int
	OverriddenManualCount int
}

// PolicyPageResult holds paginated PolicySummaryEntries.
type PolicyPageResult struct {
	Items      []PolicySummaryEntry
	NextCursor string
}

// PolicyUseCase manages Policy CRUD, exact-match evaluation, MANUAL>POLICY guard, and CONFLICT fail-safe.
type PolicyUseCase struct {
	Policies   port.PolicyStore
	Revisions  port.RevisionReader
	Agents     port.AgentDirectoryPort
	Store      port.AssignmentStore
	Reconciler port.ReconcilerDispatcher
	Now        func() time.Time
}

func (uc PolicyUseCase) nowUTC() time.Time {
	if uc.Now != nil {
		return uc.Now().UTC()
	}
	return time.Now().UTC()
}

// Create validates and saves a Policy, evaluates all live Agents, and marks overlaps as CONFLICT safely.
func (uc PolicyUseCase) Create(ctx context.Context, req CreatePolicyRequest) (PolicyEvaluationSummary, error) {
	if ctx == nil || uc.Policies == nil || uc.Revisions == nil {
		return PolicyEvaluationSummary{}, fmt.Errorf("%w: policy use case dependencies are required", domain.ErrStoreUnavailable)
	}
	if err := checkPolicyBranches(req.SelectorCEL, req.Priority, req.RemediationScript); err != nil {
		return PolicyEvaluationSummary{}, err
	}
	if _, err := uc.Revisions.GetValidatedRevision(ctx, req.DesiredRevisionID); err != nil {
		return PolicyEvaluationSummary{}, err
	}
	policyID, err := domain.NewUUIDv4()
	if err != nil {
		return PolicyEvaluationSummary{}, err
	}
	policy, err := domain.NewPolicy(policyID, req.Name, req.Selector, req.DesiredRevisionID, req.Enabled, req.ActorID, uc.nowUTC())
	if err != nil {
		return PolicyEvaluationSummary{}, err
	}
	if err := uc.Policies.Create(ctx, policy); err != nil {
		return PolicyEvaluationSummary{}, err
	}
	return uc.summarizeAndReconcilePolicy(ctx, policy, req.ActorID, true)
}

// Get fetches one Policy and its current live matched/conflict/overridden-manual breakdown.
func (uc PolicyUseCase) Get(ctx context.Context, policyID string) (PolicyEvaluationSummary, error) {
	if ctx == nil || uc.Policies == nil {
		return PolicyEvaluationSummary{}, fmt.Errorf("%w: policy store is required", domain.ErrStoreUnavailable)
	}
	if !domain.IsValidUUID(policyID) {
		return PolicyEvaluationSummary{}, fmt.Errorf("%w: policy_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	policy, err := uc.Policies.GetByID(ctx, policyID)
	if err != nil {
		return PolicyEvaluationSummary{}, err
	}
	return uc.summarizeAndReconcilePolicy(ctx, policy, "", false)
}

// List returns cursor-paginated Policies with live match/conflict/manual-override counts.
func (uc PolicyUseCase) List(ctx context.Context, query port.PolicyListQuery) (PolicyPageResult, error) {
	if ctx == nil || uc.Policies == nil {
		return PolicyPageResult{}, fmt.Errorf("%w: policy store is required", domain.ErrStoreUnavailable)
	}
	page, err := uc.Policies.List(ctx, query)
	if err != nil {
		return PolicyPageResult{}, err
	}
	enabledPolicies, err := uc.Policies.ListEnabled(ctx)
	if err != nil {
		return PolicyPageResult{}, err
	}
	items := make([]PolicySummaryEntry, 0, len(page.Items))
	for _, p := range page.Items {
		summary := uc.evaluatePolicySummaryOnly(ctx, p, enabledPolicies)
		items = append(items, PolicySummaryEntry{
			Policy:                p,
			MatchedCount:          len(summary.MatchedAgents),
			ConflictCount:         len(summary.ConflictAgents),
			OverriddenManualCount: len(summary.OverriddenManualAgents),
		})
	}
	return PolicyPageResult{Items: items, NextCursor: page.NextCursor}, nil
}

// Update modifies Policy fields, resets any prior drift circuit-breaker if revision changed, and re-evaluates Agents.
func (uc PolicyUseCase) Update(ctx context.Context, req UpdatePolicyRequest) (PolicyEvaluationSummary, error) {
	if ctx == nil || uc.Policies == nil || uc.Revisions == nil {
		return PolicyEvaluationSummary{}, fmt.Errorf("%w: policy use case dependencies are required", domain.ErrStoreUnavailable)
	}
	if err := checkPolicyBranches(req.SelectorCEL, req.Priority, req.RemediationScript); err != nil {
		return PolicyEvaluationSummary{}, err
	}
	if !domain.IsValidUUID(req.PolicyID) {
		return PolicyEvaluationSummary{}, fmt.Errorf("%w: policy_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	if err := domain.ValidateActorID(req.ActorID); err != nil {
		return PolicyEvaluationSummary{}, err
	}
	existing, err := uc.Policies.GetByID(ctx, req.PolicyID)
	if err != nil {
		return PolicyEvaluationSummary{}, err
	}

	updated := existing.Clone()
	if trimmedName := strings.TrimSpace(req.Name); trimmedName != "" {
		if len(trimmedName) > domain.MaxPolicyNameLen {
			return PolicyEvaluationSummary{}, fmt.Errorf("%w: policy name must be 1..%d characters", domain.ErrInvalidRequest, domain.MaxPolicyNameLen)
		}
		updated.Name = trimmedName
	}
	if req.ClearSelector || len(req.Selector) > 0 {
		sel, sErr := domain.ValidateSelector(req.Selector)
		if sErr != nil {
			return PolicyEvaluationSummary{}, sErr
		}
		updated.Selector = sel
	}
	revChanged := false
	if strings.TrimSpace(req.DesiredRevisionID) != "" {
		if !domain.IsValidUUID(req.DesiredRevisionID) {
			return PolicyEvaluationSummary{}, fmt.Errorf("%w: desired_revision_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
		}
		if _, rErr := uc.Revisions.GetValidatedRevision(ctx, req.DesiredRevisionID); rErr != nil {
			return PolicyEvaluationSummary{}, rErr
		}
		revChanged = updated.DesiredRevisionID != req.DesiredRevisionID
		updated.DesiredRevisionID = req.DesiredRevisionID
	}
	if req.HasEnabled {
		updated.Enabled = req.Enabled
	}
	updated.UpdatedAt = uc.nowUTC()

	if err := uc.Policies.Update(ctx, updated); err != nil {
		return PolicyEvaluationSummary{}, err
	}
	if revChanged && uc.Store != nil {
		_ = uc.resetHaltedForPolicy(ctx, updated.PolicyID)
	}
	return uc.summarizeAndReconcilePolicy(ctx, updated, req.ActorID, true)
}

// Delete removes a Policy (leaving collector configs running) and re-evaluates Agents previously owned/conflicted by it.
func (uc PolicyUseCase) Delete(ctx context.Context, policyID, actorID string) error {
	if ctx == nil || uc.Policies == nil {
		return fmt.Errorf("%w: policy store is required", domain.ErrStoreUnavailable)
	}
	if !domain.IsValidUUID(policyID) {
		return fmt.Errorf("%w: policy_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	if err := domain.ValidateActorID(actorID); err != nil {
		return err
	}
	if err := uc.Policies.Delete(ctx, policyID); err != nil {
		return err
	}
	if uc.Agents != nil {
		for _, agent := range uc.Agents.ListAgents() {
			_, _ = uc.EvaluateForAgent(ctx, agent, actorID)
		}
	}
	return nil
}

// EvaluateForAgent evaluates all enabled Policies against one live Agent and reconciles safely.
func (uc PolicyUseCase) EvaluateForAgent(ctx context.Context, agent port.LiveAgent, actorID string) (domain.PolicyEvaluation, error) {
	if ctx == nil || uc.Policies == nil {
		return domain.PolicyEvaluation{}, fmt.Errorf("%w: policy store is required", domain.ErrStoreUnavailable)
	}
	if actorID == "" {
		actorID = "policy-engine"
	}
	enabledPolicies, err := uc.Policies.ListEnabled(ctx)
	if err != nil {
		return domain.PolicyEvaluation{}, err
	}
	eval := domain.EvaluateAgentPolicies(agent.Labels(), enabledPolicies)
	if eval.Kind == domain.PolicyEvalNone {
		return eval, nil
	}

	var existing *domain.Assignment
	if uc.Store != nil {
		if a, aErr := uc.Store.GetByAgentID(ctx, agent.AgentID); aErr == nil {
			existing = &a
		}
	}
	if existing != nil && existing.ManagedBy == domain.ManagedByManual {
		// Hard rule: MANUAL > POLICY.
		return eval, domain.ErrOwnedByManual
	}
	if uc.Reconciler == nil {
		return eval, nil
	}

	if eval.Kind == domain.PolicyEvalConflict {
		ids := make([]string, 0, len(eval.MatchedPolicies))
		for _, p := range eval.MatchedPolicies {
			ids = append(ids, p.PolicyID)
		}
		_, markErr := uc.Reconciler.MarkConflict(ctx, port.MarkConflictCommand{
			AgentID:       agent.AgentID,
			EnrollmentID:  agent.EnrollmentID,
			OwnerID:       strings.Join(ids, ","),
			ConflictError: fmt.Sprintf("conflicting policies [%s] require distinct revisions [%s]", strings.Join(ids, ","), strings.Join(eval.DistinctRevs, ",")),
			ActorID:       actorID,
		})
		return eval, markErr
	}

	if existing != nil &&
		existing.ManagedBy == domain.ManagedByPolicy &&
		existing.DesiredRevisionID == eval.RevisionID &&
		(existing.State == domain.AssignmentStateEffective || existing.State == domain.AssignmentStateDriftReconcileHalted) {
		return eval, nil
	}
	_, assignErr := uc.Reconciler.Assign(ctx, port.AssignCommand{
		AgentID:        agent.AgentID,
		RevisionID:     eval.RevisionID,
		ManagedBy:      domain.ManagedByPolicy,
		OwnerID:        eval.WinningPolicyID,
		ActorID:        actorID,
		DeferIfOffline: true,
		IdempotencyKey: fmt.Sprintf("policy-%s-%s-%s", eval.WinningPolicyID, agent.AgentID, eval.RevisionID),
	})
	return eval, assignErr
}

func (uc PolicyUseCase) summarizeAndReconcilePolicy(ctx context.Context, policy domain.Policy, actorID string, apply bool) (PolicyEvaluationSummary, error) {
	enabledPolicies, err := uc.Policies.ListEnabled(ctx)
	if err != nil {
		return PolicyEvaluationSummary{}, err
	}
	if apply && uc.Agents != nil {
		for _, agent := range uc.Agents.ListAgents() {
			_, _ = uc.EvaluateForAgent(ctx, agent, actorID)
		}
	}
	return uc.evaluatePolicySummaryOnly(ctx, policy, enabledPolicies), nil
}

// ReconcileAgentByID re-evaluates enabled Policies for one Agent (e.g. right after ReleaseManualOwnership).
func (uc PolicyUseCase) ReconcileAgentByID(ctx context.Context, agentID, actorID string) (domain.Assignment, bool, error) {
	if ctx == nil || uc.Agents == nil || uc.Policies == nil || uc.Store == nil {
		return domain.Assignment{}, false, nil
	}
	live, ok := uc.Agents.GetAgent(agentID)
	if !ok || !live.ComponentsComplete {
		return domain.Assignment{}, false, nil
	}
	if _, err := uc.EvaluateForAgent(ctx, live, actorID); err != nil {
		return domain.Assignment{}, false, err
	}
	updated, err := uc.Store.GetByAgentID(ctx, agentID)
	if err != nil {
		return domain.Assignment{}, false, err
	}
	return updated, true, nil
}

func (uc PolicyUseCase) evaluatePolicySummaryOnly(ctx context.Context, policy domain.Policy, enabledPolicies []domain.Policy) PolicyEvaluationSummary {
	res := PolicyEvaluationSummary{Policy: policy}
	if uc.Agents == nil {
		return res
	}
	agents := uc.Agents.ListAgents()
	sort.Slice(agents, func(i, j int) bool { return agents[i].AgentID < agents[j].AgentID })

	for _, agent := range agents {
		if !policy.Matches(agent.Labels()) {
			continue
		}
		var isManual bool
		if uc.Store != nil {
			if a, err := uc.Store.GetByAgentID(ctx, agent.AgentID); err == nil && a.ManagedBy == domain.ManagedByManual {
				isManual = true
			}
		}
		if isManual {
			res.OverriddenManualAgents = append(res.OverriddenManualAgents, agent.AgentID)
			continue
		}
		eval := domain.EvaluateAgentPolicies(agent.Labels(), enabledPolicies)
		if eval.Kind == domain.PolicyEvalConflict {
			res.ConflictAgents = append(res.ConflictAgents, agent.AgentID)
			continue
		}
		res.MatchedAgents = append(res.MatchedAgents, agent.AgentID)
	}
	return res
}

func (uc PolicyUseCase) resetHaltedForPolicy(ctx context.Context, policyID string) error {
	assignments, err := uc.Store.ListPolicyManaged(ctx)
	if err != nil {
		return err
	}
	for _, a := range assignments {
		if a.OwnerID == policyID && (a.State == domain.AssignmentStateDriftReconcileHalted || a.DriftFailures > 0) {
			a.ResetDriftFailures()
			if a.State == domain.AssignmentStateDriftReconcileHalted {
				a.State = domain.AssignmentStateDesired
				a.LastError = ""
			}
			_ = uc.Store.Upsert(ctx, a)
		}
	}
	return nil
}

func checkPolicyBranches(cel string, priority int32, script string) error {
	if strings.TrimSpace(cel) != "" {
		return domain.ErrComplexCELSelector()
	}
	if priority != 0 {
		return domain.ErrPolicyPriorityAndMerge()
	}
	if strings.TrimSpace(script) != "" {
		return domain.ErrCustomRemediationScripts()
	}
	return nil
}
