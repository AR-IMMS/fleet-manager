package usecase

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
)

// CreateDeploymentRequest validates and initiates a snapshot-based bulk rollout.
type CreateDeploymentRequest struct {
	RevisionID              string
	TargetAgentIDs          []string
	ForceOverride           bool
	ActorID                 string
	IdempotencyKey          string
	TargetQuery             string
	CanaryPercent           uint32
	Strategy                string
	ScheduledAt             *time.Time
	AutoRollback            bool
	WaveSize                uint32
	FailureThresholdPercent uint32
}

// CreateDeploymentResult returns the persisted deployment snapshot and dedupe status.
type CreateDeploymentResult struct {
	Deployment   domain.Deployment
	Deduplicated bool
}

// RollbackDeploymentTargetRequest validates single-target rollback within a Deployment.
type RollbackDeploymentTargetRequest struct {
	DeploymentID   string
	AgentID        string
	ActorID        string
	IdempotencyKey string
	AtomicAll      bool
}

// RollbackDeploymentTargetResult reports the rolled-back target assignment.
type RollbackDeploymentTargetResult struct {
	DeploymentID string
	AgentID      string
	TargetState  domain.TargetState
	Assignment   domain.Assignment
}

// DeploymentUseCase manages bulk deployment snapshots, dynamic assignment joins, and target rollback.
type DeploymentUseCase struct {
	Revisions      port.RevisionReader
	Deployments    port.DeploymentStore
	Assignments    port.AssignmentStore
	Reconciler     port.ReconcilerDispatcher
	Runner         port.DeploymentDispatcher
	MaxConcurrency int
	Audit          func(ctx context.Context, action, resourceType, resourceID string, details map[string]string)
	Now            func() time.Time
}

func (uc DeploymentUseCase) nowUTC() time.Time {
	if uc.Now != nil {
		return uc.Now().UTC()
	}
	return time.Now().UTC()
}

// Create validates rollout options, freezes target_agent_ids into MongoDB, and triggers Wave 0 fan-out (unless scheduled).
func (uc DeploymentUseCase) Create(ctx context.Context, req CreateDeploymentRequest) (CreateDeploymentResult, error) {
	if ctx == nil {
		return CreateDeploymentResult{}, fmt.Errorf("%w: context is required", domain.ErrInvalidRequest)
	}
	if strings.TrimSpace(req.TargetQuery) != "" {
		return CreateDeploymentResult{}, domain.ErrDynamicQueryTargetResolution()
	}
	if uc.Revisions == nil || uc.Deployments == nil || uc.Runner == nil {
		return CreateDeploymentResult{}, fmt.Errorf("%w: deployment dependencies are incomplete", domain.ErrStoreUnavailable)
	}
	if err := domain.ValidateActorID(req.ActorID); err != nil {
		return CreateDeploymentResult{}, err
	}
	if err := domain.ValidateIdempotencyKey(req.IdempotencyKey); err != nil {
		return CreateDeploymentResult{}, err
	}
	if !domain.IsValidUUID(req.RevisionID) {
		return CreateDeploymentResult{}, fmt.Errorf("%w: revision_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	targetIDs, err := domain.NormalizeTargetAgentIDs(req.TargetAgentIDs)
	if err != nil {
		return CreateDeploymentResult{}, err
	}

	rev, err := uc.Revisions.GetValidatedRevision(ctx, req.RevisionID)
	if err != nil {
		return CreateDeploymentResult{}, err
	}
	depID, err := domain.NewDeploymentID()
	if err != nil {
		return CreateDeploymentResult{}, fmt.Errorf("%w: %v", domain.ErrStoreUnavailable, err)
	}
	dep, err := domain.NewDeploymentWithOptions(
		depID,
		req.IdempotencyKey,
		domain.RevisionTarget{RevisionID: rev.RevisionID, SHA256: rev.SHA256},
		targetIDs,
		req.ForceOverride,
		domain.DeploymentOptions{
			Strategy:                req.Strategy,
			CanaryPercent:           req.CanaryPercent,
			WaveSize:                req.WaveSize,
			FailureThresholdPercent: req.FailureThresholdPercent,
			AutoRollback:            req.AutoRollback,
			ScheduledAt:             req.ScheduledAt,
		},
		req.ActorID,
		uc.nowUTC(),
	)
	if err != nil {
		return CreateDeploymentResult{}, err
	}

	stored, deduplicated, err := uc.Deployments.CreateOrGetByIdempotencyKey(ctx, dep)
	if err != nil {
		return CreateDeploymentResult{}, err
	}
	if !deduplicated && stored.Status == domain.DeploymentStatusInProgress {
		waveTargets := stored.WaveTargetIDs(0)
		if len(waveTargets) == 0 {
			waveTargets = targetIDs
		}
		if err := uc.dispatchTargets(ctx, stored, waveTargets); err != nil {
			return CreateDeploymentResult{}, err
		}
	}
	return CreateDeploymentResult{Deployment: stored, Deduplicated: deduplicated}, nil
}

func (uc DeploymentUseCase) dispatchTargets(ctx context.Context, dep domain.Deployment, agentIDs []string) error {
	if len(agentIDs) == 0 {
		return nil
	}
	maxConc := uc.MaxConcurrency
	if maxConc <= 0 {
		maxConc = domain.DefaultBulkFanOutConcurrency
	}
	return uc.Runner.StartDeployment(ctx, port.RunDeploymentCommand{
		DeploymentID:   dep.DeploymentID,
		RevisionID:     dep.RevisionID,
		TargetAgentIDs: agentIDs,
		ForceOverride:  dep.ForceOverride,
		ActorID:        dep.CreatedBy,
		MaxConcurrency: maxConc,
	})
}

// Get returns full details and dynamically joined per-target assignment convergence for a Deployment.
func (uc DeploymentUseCase) Get(ctx context.Context, deploymentID string) (domain.Deployment, error) {
	if ctx == nil {
		return domain.Deployment{}, fmt.Errorf("%w: context is required", domain.ErrInvalidRequest)
	}
	if uc.Deployments == nil {
		return domain.Deployment{}, fmt.Errorf("%w: deployment store is not configured", domain.ErrStoreUnavailable)
	}
	if !domain.IsValidUUID(deploymentID) {
		return domain.Deployment{}, fmt.Errorf("%w: deployment_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	dep, err := uc.Deployments.GetByID(ctx, deploymentID)
	if err != nil {
		return domain.Deployment{}, err
	}
	if uc.Assignments == nil {
		return dep, nil
	}
	ids := collectDispatchedAgentIDs([]domain.Deployment{dep})
	if len(ids) == 0 {
		domain.EnrichDeploymentWithAssignments(&dep, nil)
		return dep, nil
	}
	assignments, err := uc.Assignments.FindByAgentIDs(ctx, ids)
	if err != nil {
		return domain.Deployment{}, err
	}
	domain.EnrichDeploymentWithAssignments(&dep, assignments)
	return dep, nil
}

// List returns descending cursor-paginated Deployment summaries joined with live assignment states.
func (uc DeploymentUseCase) List(ctx context.Context, query port.DeploymentListQuery) (port.DeploymentPage, error) {
	if ctx == nil {
		return port.DeploymentPage{}, fmt.Errorf("%w: context is required", domain.ErrInvalidRequest)
	}
	if uc.Deployments == nil {
		return port.DeploymentPage{}, fmt.Errorf("%w: deployment store is not configured", domain.ErrStoreUnavailable)
	}
	if query.Status != "" &&
		query.Status != domain.DeploymentStatusInProgress &&
		query.Status != domain.DeploymentStatusCompleted &&
		query.Status != domain.DeploymentStatusCompletedWithFailures &&
		query.Status != domain.DeploymentStatusScheduled &&
		query.Status != domain.DeploymentStatusPaused &&
		query.Status != domain.DeploymentStatusRolledBack {
		return port.DeploymentPage{}, fmt.Errorf("%w: unsupported deployment status %q", domain.ErrInvalidRequest, query.Status)
	}
	if query.Limit <= 0 {
		query.Limit = domain.DefaultDeploymentListLimit
	} else if query.Limit > domain.MaxDeploymentListLimit {
		query.Limit = domain.MaxDeploymentListLimit
	}
	query.Cursor = strings.TrimSpace(query.Cursor)

	storeQuery := port.DeploymentListQuery{
		Cursor: query.Cursor,
		Limit:  query.Limit,
	}
	if uc.Assignments == nil {
		storeQuery.Status = query.Status
	}
	page, err := uc.Deployments.List(ctx, storeQuery)
	if err != nil || uc.Assignments == nil {
		return page, err
	}

	ids := collectDispatchedAgentIDs(page.Items)
	var assignments map[string]domain.Assignment
	if len(ids) > 0 {
		assignments, err = uc.Assignments.FindByAgentIDs(ctx, ids)
		if err != nil {
			return port.DeploymentPage{}, err
		}
	}
	filtered := make([]domain.Deployment, 0, len(page.Items))
	for i := range page.Items {
		domain.EnrichDeploymentWithAssignments(&page.Items[i], assignments)
		if query.Status == "" || page.Items[i].Status == query.Status {
			filtered = append(filtered, page.Items[i])
		}
	}
	page.Items = filtered
	return page, nil
}

// RollbackTarget rolls back one target agent belonging to deploymentID after verifying
// that the active assignment is still owned by deploymentID.
func (uc DeploymentUseCase) RollbackTarget(ctx context.Context, req RollbackDeploymentTargetRequest) (RollbackDeploymentTargetResult, error) {
	if ctx == nil {
		return RollbackDeploymentTargetResult{}, fmt.Errorf("%w: context is required", domain.ErrInvalidRequest)
	}
	if req.AtomicAll {
		return RollbackDeploymentTargetResult{}, domain.ErrDistributedAtomicRollback()
	}
	if uc.Deployments == nil || uc.Reconciler == nil {
		return RollbackDeploymentTargetResult{}, fmt.Errorf("%w: deployment dependencies are incomplete", domain.ErrStoreUnavailable)
	}
	if !domain.IsValidUUID(req.DeploymentID) {
		return RollbackDeploymentTargetResult{}, fmt.Errorf("%w: deployment_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	if !domain.IsValidUUID(req.AgentID) {
		return RollbackDeploymentTargetResult{}, fmt.Errorf("%w: agent_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	if err := domain.ValidateActorID(req.ActorID); err != nil {
		return RollbackDeploymentTargetResult{}, err
	}
	if err := domain.ValidateIdempotencyKey(req.IdempotencyKey); err != nil {
		return RollbackDeploymentTargetResult{}, err
	}

	dep, err := uc.Deployments.GetByID(ctx, req.DeploymentID)
	if err != nil {
		return RollbackDeploymentTargetResult{}, err
	}
	target, found := findDeploymentTarget(dep, req.AgentID)
	if !found {
		return RollbackDeploymentTargetResult{}, domain.ErrDeploymentTargetNotFound
	}

	active, err := uc.Reconciler.GetAssignment(ctx, req.AgentID)
	if err != nil {
		if errors.Is(err, domain.ErrAssignmentNotFound) {
			return RollbackDeploymentTargetResult{}, fmt.Errorf("%w: agent has no active assignment", domain.ErrDeploymentOwnershipChanged)
		}
		return RollbackDeploymentTargetResult{}, err
	}
	if active.ManagedBy != domain.ManagedByManual || active.OwnerID != req.DeploymentID {
		return RollbackDeploymentTargetResult{}, fmt.Errorf(
			"%w: active assignment is managed_by=%s owner_id=%s",
			domain.ErrDeploymentOwnershipChanged,
			active.ManagedBy,
			active.OwnerID,
		)
	}

	prevRev := target.PreviousRevisionID
	if prevRev == "" {
		prevRev = active.PreviousRevisionID
	}
	if prevRev == "" {
		return RollbackDeploymentTargetResult{}, domain.ErrNoPreviousRevision
	}

	assignment, err := uc.Reconciler.Rollback(ctx, port.RollbackCommand{
		AgentID:          req.AgentID,
		TargetRevisionID: prevRev,
		ActorID:          req.ActorID,
		IdempotencyKey:   req.IdempotencyKey,
	})
	if err != nil {
		return RollbackDeploymentTargetResult{}, err
	}
	return RollbackDeploymentTargetResult{
		DeploymentID: dep.DeploymentID,
		AgentID:      req.AgentID,
		TargetState:  target.State,
		Assignment:   assignment,
	}, nil
}

// RecordTargetAssignOutcome translates an AgentReconciler.Assign result into a durable
// DeploymentTarget update shared between BulkDeploymentWorkflow and DirectDeploymentDispatcher.
func (uc DeploymentUseCase) RecordTargetAssignOutcome(
	ctx context.Context,
	deploymentID, agentID string,
	assignment domain.Assignment,
	assignErr error,
) (domain.DeploymentTarget, error) {
	if uc.Deployments == nil {
		return domain.DeploymentTarget{}, fmt.Errorf("%w: deployment store is required", domain.ErrStoreUnavailable)
	}
	now := uc.nowUTC()
	update := classifyTargetAssignOutcome(assignment, assignErr, now)
	dep, _, err := uc.Deployments.UpdateTarget(ctx, deploymentID, agentID, update)
	if err != nil {
		return domain.DeploymentTarget{}, err
	}
	if target, ok := findDeploymentTarget(dep, agentID); ok {
		return target, nil
	}
	return domain.DeploymentTarget{AgentID: agentID, State: update.State}, nil
}

func classifyTargetAssignOutcome(assignment domain.Assignment, assignErr error, now time.Time) port.DeploymentTargetUpdate {
	if assignErr == nil {
		return port.DeploymentTargetUpdate{
			State:              domain.TargetStateDispatched,
			ManagedBy:          domain.ManagedByManual,
			PreviousRevisionID: assignment.PreviousRevisionID,
			LastError:          assignment.LastError,
			UpdatedAt:          now,
		}
	}
	if errors.Is(assignErr, domain.ErrOwnedByManual) {
		return port.DeploymentTargetUpdate{
			State:      domain.TargetStateSkipped,
			ManagedBy:  domain.ManagedByManual,
			SkipReason: domain.SkipReasonOwnedByManual,
			UpdatedAt:  now,
		}
	}
	if errors.Is(assignErr, domain.ErrAgentOffline) {
		return port.DeploymentTargetUpdate{
			State:      domain.TargetStateSkipped,
			SkipReason: domain.SkipReasonAgentNotFoundOrRevoked,
			LastError:  truncateTargetError(assignErr.Error()),
			UpdatedAt:  now,
		}
	}
	return port.DeploymentTargetUpdate{
		State:      domain.TargetStateSkipped,
		SkipReason: domain.SkipReasonIncompatibleRuntime,
		LastError:  truncateTargetError(assignErr.Error()),
		UpdatedAt:  now,
	}
}

func collectDispatchedAgentIDs(deps []domain.Deployment) []string {
	seen := make(map[string]struct{})
	var ids []string
	for _, d := range deps {
		for _, t := range d.Targets {
			if t.State == domain.TargetStateDispatched {
				if _, ok := seen[t.AgentID]; !ok {
					seen[t.AgentID] = struct{}{}
					ids = append(ids, t.AgentID)
				}
			}
		}
	}
	return ids
}

func findDeploymentTarget(dep domain.Deployment, agentID string) (domain.DeploymentTarget, bool) {
	for _, t := range dep.Targets {
		if t.AgentID == agentID {
			return t, true
		}
	}
	return domain.DeploymentTarget{}, false
}

// AdvanceScheduledAndWaves starts due scheduled deployments, advances settled canary/rolling
// waves, and pauses or auto-rolls back deployments whose current wave exceeds its failure threshold.
func (uc DeploymentUseCase) AdvanceScheduledAndWaves(ctx context.Context) (int, error) {
	if ctx == nil || uc.Deployments == nil || uc.Runner == nil {
		return 0, nil
	}
	stagedStore, ok := uc.Deployments.(port.StagedDeploymentStore)
	if !ok {
		return 0, nil
	}
	deps, err := stagedStore.ListActiveStaged(ctx)
	if err != nil || len(deps) == 0 {
		return 0, err
	}

	var assignments map[string]domain.Assignment
	if uc.Assignments != nil {
		if ids := collectDispatchedAgentIDs(deps); len(ids) > 0 {
			assignments, err = uc.Assignments.FindByAgentIDs(ctx, ids)
			if err != nil {
				return 0, err
			}
		}
	}

	now := uc.nowUTC()
	progressed := 0
	for i := range deps {
		dep := deps[i]
		if dep.Status == domain.DeploymentStatusScheduled {
			if dep.ScheduledAt != nil && now.Before(*dep.ScheduledAt) {
				continue
			}
			if err := stagedStore.UpdateDeploymentProgress(ctx, dep.DeploymentID, domain.DeploymentStatusInProgress, 0, "", now); err != nil {
				return progressed, err
			}
			if err := uc.dispatchTargets(ctx, dep, dep.WaveTargetIDs(0)); err != nil {
				return progressed, err
			}
			if uc.Audit != nil {
				uc.Audit(ctx, "fleet.deployment.scheduled_started", "fleet.deployment", dep.DeploymentID, map[string]string{"strategy": dep.Strategy})
			}
			progressed++
			continue
		}

		if dep.Status != domain.DeploymentStatusInProgress || dep.TotalWaves <= 1 {
			continue
		}
		if uc.Assignments != nil {
			domain.EnrichDeploymentWithAssignments(&dep, assignments)
		}
		waveTotal, settled, failed, pendingQueue := evaluateWaveTargets(dep.Targets, dep.CurrentWave)
		if waveTotal == 0 || pendingQueue > 0 {
			continue
		}
		threshold := dep.FailureThresholdPercent
		if threshold == 0 {
			threshold = domain.DefaultFailureThresholdPercent
		}
		if failed > 0 && uint32(failed*100) >= uint32(waveTotal)*threshold {
			nextStatus := domain.DeploymentStatusPaused
			reason := fmt.Sprintf("paused: wave %d exceeded %d%% failure threshold (%d/%d failed)", dep.CurrentWave, threshold, failed, waveTotal)
			if dep.AutoRollback {
				uc.autoRollbackDeploymentTargets(ctx, dep)
				nextStatus = domain.DeploymentStatusRolledBack
				reason = fmt.Sprintf("auto-rollback: wave %d exceeded %d%% failure threshold (%d/%d failed)", dep.CurrentWave, threshold, failed, waveTotal)
			}
			if err := stagedStore.UpdateDeploymentProgress(ctx, dep.DeploymentID, nextStatus, dep.CurrentWave, reason, now); err != nil {
				return progressed, err
			}
			if uc.Audit != nil {
				action := "fleet.deployment.paused"
				if dep.AutoRollback {
					action = "fleet.deployment.auto_rolled_back"
				}
				uc.Audit(ctx, action, "fleet.deployment", dep.DeploymentID, map[string]string{"reason": reason})
			}
			progressed++
			continue
		}
		if settled == waveTotal && dep.CurrentWave+1 < dep.TotalWaves {
			nextWave := dep.CurrentWave + 1
			if err := stagedStore.UpdateDeploymentProgress(ctx, dep.DeploymentID, domain.DeploymentStatusInProgress, nextWave, "", now); err != nil {
				return progressed, err
			}
			if err := uc.dispatchTargets(ctx, dep, dep.WaveTargetIDs(nextWave)); err != nil {
				return progressed, err
			}
			if uc.Audit != nil {
				uc.Audit(ctx, "fleet.deployment.wave_advanced", "fleet.deployment", dep.DeploymentID, map[string]string{"wave": fmt.Sprintf("%d", nextWave)})
			}
			progressed++
		}
	}
	return progressed, nil
}

func evaluateWaveTargets(targets []domain.DeploymentTarget, wave int) (total, settled, failed, pendingQueue int) {
	for _, t := range targets {
		if t.WaveIndex != wave {
			continue
		}
		total++
		switch t.State {
		case domain.TargetStateQueued:
			pendingQueue++
		case domain.TargetStateSkipped:
			settled++
			if t.SkipReason == domain.SkipReasonIncompatibleRuntime {
				failed++
			}
		case domain.TargetStateDispatched:
			switch t.AssignmentState {
			case domain.AssignmentStateConverged:
				settled++
			case domain.AssignmentStateError:
				settled++
				failed++
			}
		}
	}
	return total, settled, failed, pendingQueue
}

func (uc DeploymentUseCase) autoRollbackDeploymentTargets(ctx context.Context, dep domain.Deployment) {
	if uc.Reconciler == nil {
		return
	}
	for _, t := range dep.Targets {
		if t.State != domain.TargetStateDispatched || t.PreviousRevisionID == "" {
			continue
		}
		_, _ = uc.Reconciler.Rollback(ctx, port.RollbackCommand{
			AgentID:          t.AgentID,
			TargetRevisionID: t.PreviousRevisionID,
			ActorID:          "auto-rollback",
			IdempotencyKey:   fmt.Sprintf("auto-rb-%s-%s", dep.DeploymentID, t.AgentID),
		})
	}
}

func truncateTargetError(msg string) string {
	trimmed := strings.TrimSpace(msg)
	if len(trimmed) <= domain.MaxLastErrorLength {
		return trimmed
	}
	return strings.TrimSpace(trimmed[:domain.MaxLastErrorLength])
}
