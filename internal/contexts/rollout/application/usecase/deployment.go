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

// ResumeDeploymentRequest validates resuming a PAUSED Deployment.
type ResumeDeploymentRequest struct {
	DeploymentID   string
	ActorID        string
	IdempotencyKey string
}

// CancelDeploymentRequest validates cancelling a non-terminal Deployment.
type CancelDeploymentRequest struct {
	DeploymentID   string
	ActorID        string
	IdempotencyKey string
}

// DeploymentUseCase manages bulk deployment snapshots, dynamic assignment joins, and target rollback.
type DeploymentUseCase struct {
	Revisions      port.RevisionReader
	Deployments    port.DeploymentStore
	Assignments    port.AssignmentStore
	Agents         port.AgentDirectoryPort
	Reconciler     port.ReconcilerDispatcher
	Runner         port.DeploymentDispatcher
	MaxConcurrency int
	Audit          func(ctx context.Context, action, resourceType, resourceID string, details map[string]string)
	OnUpdated      func(ctx context.Context, dep domain.Deployment)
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
		domain.RevisionTarget{ConfigID: rev.ConfigID, RevisionID: rev.RevisionID, Version: rev.Version, SHA256: rev.SHA256},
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
	if !deduplicated && uc.OnUpdated != nil {
		uc.OnUpdated(ctx, stored)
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
		query.Status != domain.DeploymentStatusRolledBack &&
		query.Status != domain.DeploymentStatusCancelled {
		return port.DeploymentPage{}, fmt.Errorf("%w: unsupported deployment status %q", domain.ErrInvalidRequest, query.Status)
	}
	if query.ConfigID != "" && !domain.IsValidUUID(query.ConfigID) {
		return port.DeploymentPage{}, fmt.Errorf("%w: config_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	if query.RevisionID != "" && !domain.IsValidUUID(query.RevisionID) {
		return port.DeploymentPage{}, fmt.Errorf("%w: revision_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	if query.Limit <= 0 {
		query.Limit = domain.DefaultDeploymentListLimit
	} else if query.Limit > domain.MaxDeploymentListLimit {
		query.Limit = domain.MaxDeploymentListLimit
	}
	query.Cursor = strings.TrimSpace(query.Cursor)

	storeQuery := port.DeploymentListQuery{
		Cursor:     query.Cursor,
		Limit:      query.Limit,
		ConfigID:   query.ConfigID,
		RevisionID: query.RevisionID,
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

// ListTargets returns ascending agent_id cursor-paginated targets for one Deployment,
// enriched with live assignment state, rollback eligibility, and agent hostname for the page only.
func (uc DeploymentUseCase) ListTargets(ctx context.Context, query port.DeploymentTargetListQuery) (port.DeploymentTargetPage, error) {
	if ctx == nil {
		return port.DeploymentTargetPage{}, fmt.Errorf("%w: context is required", domain.ErrInvalidRequest)
	}
	if uc.Deployments == nil {
		return port.DeploymentTargetPage{}, fmt.Errorf("%w: deployment store is not configured", domain.ErrStoreUnavailable)
	}
	if !domain.IsValidUUID(query.DeploymentID) {
		return port.DeploymentTargetPage{}, fmt.Errorf("%w: deployment_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	if query.Cursor != "" && !domain.IsValidUUID(query.Cursor) {
		return port.DeploymentTargetPage{}, fmt.Errorf("%w: invalid deployment target cursor", domain.ErrInvalidRequest)
	}
	if query.HasWaveIndex && query.WaveIndex < 0 {
		return port.DeploymentTargetPage{}, fmt.Errorf("%w: wave_index must be >= 0", domain.ErrInvalidRequest)
	}
	if query.State != "" &&
		query.State != domain.TargetStateQueued &&
		query.State != domain.TargetStateDispatched &&
		query.State != domain.TargetStateSkipped {
		return port.DeploymentTargetPage{}, fmt.Errorf("%w: unsupported target state %q", domain.ErrInvalidRequest, query.State)
	}
	if query.AssignmentState != "" &&
		query.AssignmentState != domain.AssignmentStatePending &&
		query.AssignmentState != domain.AssignmentStateConverged &&
		query.AssignmentState != domain.AssignmentStateError {
		return port.DeploymentTargetPage{}, fmt.Errorf("%w: unsupported assignment_state %q", domain.ErrInvalidRequest, query.AssignmentState)
	}
	if query.Limit <= 0 {
		query.Limit = domain.DefaultDeploymentTargetListLim
	} else if query.Limit > domain.MaxDeploymentTargetListLimit {
		query.Limit = domain.MaxDeploymentTargetListLimit
	}

	// Ensure deployment exists before returning an empty target page.
	var cachedDep *domain.Deployment
	lifecycle, hasLifecycle := uc.Deployments.(port.DeploymentLifecycleStore)
	dep, err := uc.Deployments.GetByID(ctx, query.DeploymentID)
	if err != nil {
		return port.DeploymentTargetPage{}, err
	}
	if !hasLifecycle {
		cachedDep = &dep
	}

	effectiveQuery := query
	if query.AssignmentState != "" {
		// Only DISPATCHED targets have an assignment_state.
		if query.State != "" && query.State != domain.TargetStateDispatched {
			return port.DeploymentTargetPage{Items: []domain.DeploymentTarget{}}, nil
		}
		effectiveQuery.State = domain.TargetStateDispatched
	}

	var matched []domain.DeploymentTarget
	var nextCursor string
	var assignments map[string]domain.Assignment

	if hasLifecycle && query.AssignmentState == "" {
		page, err := lifecycle.ListTargets(ctx, effectiveQuery)
		if err != nil {
			return port.DeploymentTargetPage{}, err
		}
		matched = page.Items
		nextCursor = page.NextCursor
		assignments, err = uc.loadAssignmentsForTargets(ctx, matched)
		if err != nil {
			return port.DeploymentTargetPage{}, err
		}
	} else {
		assignments = map[string]domain.Assignment{}
		cursor := effectiveQuery.Cursor
		chunkLimit := effectiveQuery.Limit
		if query.AssignmentState != "" {
			chunkLimit = domain.MaxDeploymentTargetListLimit
		}
		for {
			var chunk port.DeploymentTargetPage
			var err error
			if hasLifecycle {
				chunkQuery := effectiveQuery
				chunkQuery.Cursor = cursor
				chunkQuery.Limit = chunkLimit
				chunk, err = lifecycle.ListTargets(ctx, chunkQuery)
				if err != nil {
					return port.DeploymentTargetPage{}, err
				}
			} else {
				chunk = filterTargetsInMemory(cachedDep.Targets, effectiveQuery, cursor)
			}
			chunkAssignments, err := uc.loadAssignmentsForTargets(ctx, chunk.Items)
			if err != nil {
				return port.DeploymentTargetPage{}, err
			}
			for id, a := range chunkAssignments {
				assignments[id] = a
			}
			for i := range chunk.Items {
				t := chunk.Items[i]
				if t.State == domain.TargetStateDispatched {
					if a, ok := chunkAssignments[t.AgentID]; ok {
						t.AssignmentState = a.DeriveState()
						if !a.UpdatedAt.IsZero() && a.UpdatedAt.After(t.UpdatedAt) {
							t.UpdatedAt = a.UpdatedAt
						}
						if a.LastError != "" {
							t.LastError = a.LastError
						}
					} else {
						t.AssignmentState = domain.AssignmentStatePending
					}
				}
				if query.AssignmentState != "" && t.AssignmentState != query.AssignmentState {
					continue
				}
				if len(matched) == query.Limit {
					nextCursor = matched[len(matched)-1].AgentID
					break
				}
				matched = append(matched, t)
			}
			if nextCursor != "" || chunk.NextCursor == "" || !hasLifecycle {
				break
			}
			cursor = chunk.NextCursor
		}
	}

	hostnames := uc.resolveHostnames(ctx, matched)
	for i := range matched {
		if matched[i].State == domain.TargetStateDispatched {
			active, hasActive := assignments[matched[i].AgentID]
			if hasActive {
				matched[i].AssignmentState = active.DeriveState()
				if !active.UpdatedAt.IsZero() && active.UpdatedAt.After(matched[i].UpdatedAt) {
					matched[i].UpdatedAt = active.UpdatedAt
				}
				if active.LastError != "" {
					matched[i].LastError = active.LastError
				}
			} else {
				matched[i].AssignmentState = domain.AssignmentStatePending
			}
			prevRev := matched[i].PreviousRevisionID
			if prevRev == "" && hasActive {
				prevRev = active.PreviousRevisionID
			}
			owned := !hasActive || (active.ManagedBy == domain.ManagedByManual && active.OwnerID == query.DeploymentID)
			matched[i].CanRollback = prevRev != "" && owned
		}
		if host, ok := hostnames[matched[i].AgentID]; ok && host != "" {
			matched[i].Hostname = host
		}
	}
	return port.DeploymentTargetPage{
		Items:      matched,
		NextCursor: nextCursor,
	}, nil
}

// Resume transitions a PAUSED Deployment back to IN_PROGRESS and dispatches remaining QUEUED targets.
func (uc DeploymentUseCase) Resume(ctx context.Context, req ResumeDeploymentRequest) (domain.Deployment, error) {
	if ctx == nil {
		return domain.Deployment{}, fmt.Errorf("%w: context is required", domain.ErrInvalidRequest)
	}
	if uc.Deployments == nil || uc.Runner == nil {
		return domain.Deployment{}, fmt.Errorf("%w: deployment dependencies are incomplete", domain.ErrStoreUnavailable)
	}
	if !domain.IsValidUUID(req.DeploymentID) {
		return domain.Deployment{}, fmt.Errorf("%w: deployment_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	if err := domain.ValidateActorID(req.ActorID); err != nil {
		return domain.Deployment{}, err
	}
	if err := domain.ValidateIdempotencyKey(req.IdempotencyKey); err != nil {
		return domain.Deployment{}, err
	}

	now := uc.nowUTC()
	var dep domain.Deployment
	var err error
	if lifecycle, ok := uc.Deployments.(port.DeploymentLifecycleStore); ok {
		dep, err = lifecycle.ResumeDeployment(ctx, req.DeploymentID, now)
		if err != nil {
			return domain.Deployment{}, err
		}
	} else {
		dep, err = uc.Deployments.GetByID(ctx, req.DeploymentID)
		if err != nil {
			return domain.Deployment{}, err
		}
		if !dep.CanResume() {
			return domain.Deployment{}, domain.ErrDeploymentNotPaused
		}
		if staged, ok := uc.Deployments.(port.StagedDeploymentStore); ok {
			if err := staged.UpdateDeploymentProgress(ctx, dep.DeploymentID, domain.DeploymentStatusInProgress, dep.CurrentWave, "", now); err != nil {
				return domain.Deployment{}, err
			}
		}
		dep.Status = domain.DeploymentStatusInProgress
		dep.PausedReason = ""
		dep.UpdatedAt = now
	}

	queuedIDs, targetWave := nextQueuedWaveTargets(dep)
	if len(queuedIDs) > 0 {
		if targetWave != dep.CurrentWave {
			dep.CurrentWave = targetWave
			if staged, ok := uc.Deployments.(port.StagedDeploymentStore); ok {
				if err := staged.UpdateDeploymentProgress(ctx, dep.DeploymentID, domain.DeploymentStatusInProgress, targetWave, "", now); err != nil {
					return domain.Deployment{}, err
				}
			}
		}
		if err := uc.dispatchTargets(ctx, dep, queuedIDs); err != nil {
			return domain.Deployment{}, err
		}
	}

	if uc.Audit != nil {
		uc.Audit(ctx, "fleet.deployment.resumed", "fleet.deployment", dep.DeploymentID, map[string]string{
			"actor_id":        req.ActorID,
			"idempotency_key": req.IdempotencyKey,
			"wave":            fmt.Sprintf("%d", dep.CurrentWave),
			"queued_dispatch": fmt.Sprintf("%d", len(queuedIDs)),
		})
	}
	if uc.Assignments != nil && len(dep.Targets) > 0 {
		ids := collectDispatchedAgentIDs([]domain.Deployment{dep})
		if len(ids) > 0 {
			assignments, aErr := uc.Assignments.FindByAgentIDs(ctx, ids)
			if aErr != nil {
				return domain.Deployment{}, aErr
			}
			domain.EnrichDeploymentWithAssignments(&dep, assignments)
		} else {
			domain.EnrichDeploymentWithAssignments(&dep, nil)
		}
	}
	if uc.OnUpdated != nil {
		uc.OnUpdated(ctx, dep)
	}
	return dep, nil
}

// Cancel transitions a SCHEDULED, PAUSED, or IN_PROGRESS Deployment to CANCELLED and skips remaining QUEUED targets.
func (uc DeploymentUseCase) Cancel(ctx context.Context, req CancelDeploymentRequest) (domain.Deployment, error) {
	if ctx == nil {
		return domain.Deployment{}, fmt.Errorf("%w: context is required", domain.ErrInvalidRequest)
	}
	if uc.Deployments == nil {
		return domain.Deployment{}, fmt.Errorf("%w: deployment store is not configured", domain.ErrStoreUnavailable)
	}
	if !domain.IsValidUUID(req.DeploymentID) {
		return domain.Deployment{}, fmt.Errorf("%w: deployment_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	if err := domain.ValidateActorID(req.ActorID); err != nil {
		return domain.Deployment{}, err
	}
	if err := domain.ValidateIdempotencyKey(req.IdempotencyKey); err != nil {
		return domain.Deployment{}, err
	}

	now := uc.nowUTC()
	var dep domain.Deployment
	var err error
	if lifecycle, ok := uc.Deployments.(port.DeploymentLifecycleStore); ok {
		dep, err = lifecycle.CancelDeployment(ctx, req.DeploymentID, now)
		if err != nil {
			return domain.Deployment{}, err
		}
	} else {
		dep, err = uc.Deployments.GetByID(ctx, req.DeploymentID)
		if err != nil {
			return domain.Deployment{}, err
		}
		if !dep.CanCancel() {
			return domain.Deployment{}, domain.ErrDeploymentAlreadyTerminal
		}
		for _, t := range dep.Targets {
			if t.State == domain.TargetStateQueued {
				_, _, uErr := uc.Deployments.UpdateTarget(ctx, dep.DeploymentID, t.AgentID, port.DeploymentTargetUpdate{
					State:              domain.TargetStateSkipped,
					SkipReason:         domain.SkipReasonDeploymentCancelled,
					UpdatedAt:          now,
					OnlyIfCurrentState: domain.TargetStateQueued,
				})
				if uErr != nil {
					return domain.Deployment{}, uErr
				}
			}
		}
		dep.ApplyCancellation(now)
		if staged, ok := uc.Deployments.(port.StagedDeploymentStore); ok {
			if err := staged.UpdateDeploymentProgress(ctx, dep.DeploymentID, domain.DeploymentStatusCancelled, dep.CurrentWave, "", now); err != nil {
				return domain.Deployment{}, err
			}
		}
	}

	if uc.Audit != nil {
		uc.Audit(ctx, "fleet.deployment.cancelled", "fleet.deployment", dep.DeploymentID, map[string]string{
			"actor_id":        req.ActorID,
			"idempotency_key": req.IdempotencyKey,
		})
	}
	// Reload full targets when we need dynamic assignment convergence counts for summary.
	if uc.Assignments != nil {
		fullDep, gErr := uc.Deployments.GetByID(ctx, dep.DeploymentID)
		if gErr == nil {
			dep = fullDep
		}
		ids := collectDispatchedAgentIDs([]domain.Deployment{dep})
		if len(ids) > 0 {
			assignments, aErr := uc.Assignments.FindByAgentIDs(ctx, ids)
			if aErr != nil {
				return domain.Deployment{}, aErr
			}
			domain.EnrichDeploymentWithAssignments(&dep, assignments)
		} else {
			domain.EnrichDeploymentWithAssignments(&dep, nil)
		}
	}
	dep.Status = domain.DeploymentStatusCancelled
	dep.PausedReason = ""
	if uc.OnUpdated != nil {
		uc.OnUpdated(ctx, dep)
	}
	return dep, nil
}

func (uc DeploymentUseCase) loadAssignmentsForTargets(ctx context.Context, targets []domain.DeploymentTarget) (map[string]domain.Assignment, error) {
	if uc.Assignments == nil || len(targets) == 0 {
		return map[string]domain.Assignment{}, nil
	}
	var ids []string
	for _, t := range targets {
		if t.State == domain.TargetStateDispatched {
			ids = append(ids, t.AgentID)
		}
	}
	if len(ids) == 0 {
		return map[string]domain.Assignment{}, nil
	}
	return uc.Assignments.FindByAgentIDs(ctx, ids)
}

func (uc DeploymentUseCase) resolveHostnames(ctx context.Context, targets []domain.DeploymentTarget) map[string]string {
	out := make(map[string]string, len(targets))
	if uc.Agents == nil || len(targets) == 0 {
		return out
	}
	ids := make([]string, 0, len(targets))
	for _, t := range targets {
		ids = append(ids, t.AgentID)
	}
	if batch, ok := uc.Agents.(port.BatchAgentDirectoryPort); ok {
		agents := batch.GetAgentsByIDs(ctx, ids)
		for id, a := range agents {
			if a.Hostname != "" {
				out[id] = a.Hostname
			}
		}
		return out
	}
	for _, id := range ids {
		if a, ok := uc.Agents.GetAgent(id); ok && a.Hostname != "" {
			out[id] = a.Hostname
		}
	}
	return out
}

func filterTargetsInMemory(targets []domain.DeploymentTarget, query port.DeploymentTargetListQuery, cursor string) port.DeploymentTargetPage {
	filtered := make([]domain.DeploymentTarget, 0, len(targets))
	for _, t := range targets {
		if query.HasWaveIndex && t.WaveIndex != query.WaveIndex {
			continue
		}
		if query.State != "" && t.State != query.State {
			continue
		}
		if cursor != "" && t.AgentID <= cursor {
			continue
		}
		filtered = append(filtered, t)
	}
	return port.DeploymentTargetPage{Items: filtered}
}

func nextQueuedWaveTargets(dep domain.Deployment) ([]string, int) {
	var currentIDs []string
	nextWave := -1
	for _, t := range dep.Targets {
		if t.State != domain.TargetStateQueued {
			continue
		}
		if t.WaveIndex == dep.CurrentWave {
			currentIDs = append(currentIDs, t.AgentID)
		} else if t.WaveIndex > dep.CurrentWave && (nextWave == -1 || t.WaveIndex < nextWave) {
			nextWave = t.WaveIndex
		}
	}
	if len(currentIDs) > 0 {
		return currentIDs, dep.CurrentWave
	}
	if nextWave == -1 {
		return nil, dep.CurrentWave
	}
	var nextIDs []string
	for _, t := range dep.Targets {
		if t.State == domain.TargetStateQueued && t.WaveIndex == nextWave {
			nextIDs = append(nextIDs, t.AgentID)
		}
	}
	return nextIDs, nextWave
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
	casStore, hasCAS := uc.Deployments.(interface {
		CompareAndUpdateProgress(context.Context, string, domain.DeploymentStatus, int, domain.DeploymentStatus, int, string, time.Time) (bool, error)
	})
	updateProgress := func(dep domain.Deployment, nextStatus domain.DeploymentStatus, nextWave int, reason string) (bool, error) {
		if hasCAS {
			return casStore.CompareAndUpdateProgress(ctx, dep.DeploymentID, dep.Status, dep.CurrentWave, nextStatus, nextWave, reason, now)
		}
		if err := stagedStore.UpdateDeploymentProgress(ctx, dep.DeploymentID, nextStatus, nextWave, reason, now); err != nil {
			return false, err
		}
		return true, nil
	}
	progressed := 0
	for i := range deps {
		dep := deps[i]
		if dep.Status == domain.DeploymentStatusScheduled {
			if dep.ScheduledAt != nil && now.Before(*dep.ScheduledAt) {
				continue
			}
			updated, err := updateProgress(dep, domain.DeploymentStatusInProgress, 0, "")
			if err != nil {
				return progressed, err
			}
			if !updated {
				continue
			}
			if err := uc.dispatchTargets(ctx, dep, dep.WaveTargetIDs(0)); err != nil {
				return progressed, err
			}
			if uc.Audit != nil {
				uc.Audit(ctx, "fleet.deployment.scheduled_started", "fleet.deployment", dep.DeploymentID, map[string]string{"strategy": dep.Strategy})
			}
			if uc.OnUpdated != nil {
				dep.Status = domain.DeploymentStatusInProgress
				dep.CurrentWave = 0
				dep.UpdatedAt = now
				uc.OnUpdated(ctx, dep)
			}
			progressed++
			continue
		}

		if dep.Status != domain.DeploymentStatusInProgress || (dep.TotalWaves <= 1 && !dep.AutoRollback) {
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
				nextStatus = domain.DeploymentStatusRolledBack
				reason = fmt.Sprintf("auto-rollback: wave %d exceeded %d%% failure threshold (%d/%d failed)", dep.CurrentWave, threshold, failed, waveTotal)
			}
			// Win optimistic CAS BEFORE executing rollback mutations so a concurrent cancel or peer leader never double-rolls back.
			updated, err := updateProgress(dep, nextStatus, dep.CurrentWave, reason)
			if err != nil {
				return progressed, err
			}
			if !updated {
				continue
			}
			rolledBack := 0
			rbFailed := 0
			if dep.AutoRollback {
				rolledBack, rbFailed = uc.autoRollbackDeploymentTargets(ctx, dep)
				reason = fmt.Sprintf("auto-rollback: wave %d exceeded %d%% failure threshold (%d/%d failed; %d rolled back, %d rollback failed)", dep.CurrentWave, threshold, failed, waveTotal, rolledBack, rbFailed)
				// Best-effort persist enriched rollback counts without overwriting a concurrent state change.
				_, _ = updateProgress(domain.Deployment{
					DeploymentID: dep.DeploymentID,
					Status:       nextStatus,
					CurrentWave:  dep.CurrentWave,
				}, nextStatus, dep.CurrentWave, reason)
			}
			if uc.Audit != nil {
				action := "fleet.deployment.paused"
				details := map[string]string{"reason": reason}
				if dep.AutoRollback {
					action = "fleet.deployment.auto_rolled_back"
					details["rolled_back_count"] = fmt.Sprintf("%d", rolledBack)
					details["rollback_failed_count"] = fmt.Sprintf("%d", rbFailed)
				}
				uc.Audit(ctx, action, "fleet.deployment", dep.DeploymentID, details)
			}
			if uc.OnUpdated != nil {
				dep.Status = nextStatus
				dep.PausedReason = reason
				dep.UpdatedAt = now
				uc.OnUpdated(ctx, dep)
			}
			progressed++
			continue
		}
		if settled == waveTotal && dep.CurrentWave+1 < dep.TotalWaves {
			nextWave := dep.CurrentWave + 1
			updated, err := updateProgress(dep, domain.DeploymentStatusInProgress, nextWave, "")
			if err != nil {
				return progressed, err
			}
			if !updated {
				continue
			}
			if err := uc.dispatchTargets(ctx, dep, dep.WaveTargetIDs(nextWave)); err != nil {
				return progressed, err
			}
			if uc.Audit != nil {
				uc.Audit(ctx, "fleet.deployment.wave_advanced", "fleet.deployment", dep.DeploymentID, map[string]string{"wave": fmt.Sprintf("%d", nextWave)})
			}
			if uc.OnUpdated != nil {
				dep.Status = domain.DeploymentStatusInProgress
				dep.CurrentWave = nextWave
				dep.UpdatedAt = now
				uc.OnUpdated(ctx, dep)
			}
			progressed++
		} else if settled == waveTotal && dep.CurrentWave+1 >= dep.TotalWaves {
			// Persist terminal status so settled deployments leave ListActiveStaged and never starve newer waves.
			termStatus := domain.DeploymentStatusCompleted
			if failed > 0 {
				termStatus = domain.DeploymentStatusCompletedWithFailures
			}
			updated, err := updateProgress(dep, termStatus, dep.CurrentWave, "")
			if err != nil {
				return progressed, err
			}
			if !updated {
				continue
			}
			if uc.OnUpdated != nil {
				dep.Status = termStatus
				dep.UpdatedAt = now
				uc.OnUpdated(ctx, dep)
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

func (uc DeploymentUseCase) autoRollbackDeploymentTargets(ctx context.Context, dep domain.Deployment) (rolledBack int, failed int) {
	if uc.Reconciler == nil {
		return 0, 0
	}
	for _, t := range dep.Targets {
		if t.State != domain.TargetStateDispatched || t.PreviousRevisionID == "" {
			continue
		}
		// Never overwrite an assignment that has since been reassigned to another owner/deployment.
		active, err := uc.Reconciler.GetAssignment(ctx, t.AgentID)
		if err != nil || active.ManagedBy != domain.ManagedByManual || active.OwnerID != dep.DeploymentID {
			continue
		}
		if _, err := uc.Reconciler.Rollback(ctx, port.RollbackCommand{
			AgentID:          t.AgentID,
			TargetRevisionID: t.PreviousRevisionID,
			ActorID:          "auto-rollback",
			IdempotencyKey:   fmt.Sprintf("auto-rb-%s-%s", dep.DeploymentID, t.AgentID),
		}); err == nil {
			rolledBack++
		} else {
			failed++
		}
	}
	return rolledBack, failed
}

func truncateTargetError(msg string) string {
	trimmed := strings.TrimSpace(msg)
	if len(trimmed) <= domain.MaxLastErrorLength {
		return trimmed
	}
	return strings.TrimSpace(trimmed[:domain.MaxLastErrorLength])
}
