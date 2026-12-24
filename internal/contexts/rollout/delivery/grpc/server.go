// Package grpc exposes RolloutService over the private mTLS gRPC server.
package grpc

import (
	"context"
	"fmt"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
	fleetrolloutv1 "github.com/AR-IMMS/fleet-manager/internal/gen/fleet/rollout/v1"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Dependencies holds the Rollout application dispatcher, deployment, and policy use cases required by gRPC.
type Dependencies struct {
	Dispatcher  port.ReconcilerDispatcher
	Deployments usecase.DeploymentUseCase
	Policies    usecase.PolicyUseCase
}

// Handler implements fleetrolloutv1.RolloutServiceServer.
type Handler struct {
	fleetrolloutv1.UnimplementedRolloutServiceServer
	dispatcher  port.ReconcilerDispatcher
	deployments usecase.DeploymentUseCase
	policies    usecase.PolicyUseCase
}

// NewHandler verifies required Rollout dependencies before registration.
func NewHandler(deps Dependencies) (*Handler, error) {
	if deps.Dispatcher == nil {
		return nil, fmt.Errorf("rollout dispatcher is required")
	}
	if deps.Deployments.Deployments == nil || deps.Deployments.Revisions == nil || deps.Deployments.Reconciler == nil || deps.Deployments.Runner == nil {
		return nil, fmt.Errorf("rollout deployment use case dependencies are required")
	}
	if deps.Policies.Policies == nil {
		return nil, fmt.Errorf("rollout policy store is required")
	}
	return &Handler{
		dispatcher:  deps.Dispatcher,
		deployments: deps.Deployments,
		policies:    deps.Policies,
	}, nil
}

// Register binds RolloutService onto registrar.
func (h *Handler) Register(registrar grpc.ServiceRegistrar) {
	fleetrolloutv1.RegisterRolloutServiceServer(registrar, h)
}

// AssignAgent assigns a validated revision to a single online Linux Agent under MANUAL ownership.
func (h *Handler) AssignAgent(ctx context.Context, req *fleetrolloutv1.AssignAgentRequest) (*fleetrolloutv1.AssignAgentResponse, error) {
	if req == nil {
		return nil, mapError(fmt.Errorf("%w: request is required", domain.ErrInvalidRequest))
	}
	caller, err := requireCallerContext(ctx, req.GetIdempotencyKey())
	if err != nil {
		return nil, err
	}
	assignment, err := h.dispatcher.Assign(ctx, port.AssignCommand{
		AgentID:        req.GetAgentId(),
		RevisionID:     req.GetRevisionId(),
		ManagedBy:      domain.ManagedByManual,
		OwnerID:        caller.ActorID,
		ActorID:        caller.ActorID,
		ForceOverride:  true,
		IdempotencyKey: caller.IdempotencyKey,
	})
	if err != nil {
		return nil, mapError(err)
	}
	return &fleetrolloutv1.AssignAgentResponse{Assignment: toProtoAssignment(assignment)}, nil
}

// GetAssignment reads the current convergence state of a single Agent assignment.
func (h *Handler) GetAssignment(ctx context.Context, req *fleetrolloutv1.GetAssignmentRequest) (*fleetrolloutv1.GetAssignmentResponse, error) {
	if req == nil {
		return nil, mapError(fmt.Errorf("%w: request is required", domain.ErrInvalidRequest))
	}
	assignment, err := h.dispatcher.GetAssignment(ctx, req.GetAgentId())
	if err != nil {
		return nil, mapError(err)
	}
	return &fleetrolloutv1.GetAssignmentResponse{Assignment: toProtoAssignment(assignment)}, nil
}

// RollbackAgent restores previous_revision_id (or an explicit target revision).
func (h *Handler) RollbackAgent(ctx context.Context, req *fleetrolloutv1.RollbackAgentRequest) (*fleetrolloutv1.RollbackAgentResponse, error) {
	if req == nil {
		return nil, mapError(fmt.Errorf("%w: request is required", domain.ErrInvalidRequest))
	}
	caller, err := requireCallerContext(ctx, req.GetIdempotencyKey())
	if err != nil {
		return nil, err
	}
	assignment, err := h.dispatcher.Rollback(ctx, port.RollbackCommand{
		AgentID:          req.GetAgentId(),
		TargetRevisionID: req.GetTargetRevisionId(),
		ActorID:          caller.ActorID,
		IdempotencyKey:   caller.IdempotencyKey,
	})
	if err != nil {
		return nil, mapError(err)
	}
	return &fleetrolloutv1.RollbackAgentResponse{Assignment: toProtoAssignment(assignment)}, nil
}

// ReleaseManualOwnership unlocks a MANUAL assignment so Policy reconciliation can resume.
func (h *Handler) ReleaseManualOwnership(ctx context.Context, req *fleetrolloutv1.ReleaseManualOwnershipRequest) (*fleetrolloutv1.ReleaseManualOwnershipResponse, error) {
	if req == nil {
		return nil, mapError(fmt.Errorf("%w: request is required", domain.ErrInvalidRequest))
	}
	caller, err := requireCallerContext(ctx, req.GetIdempotencyKey())
	if err != nil {
		return nil, err
	}
	assignment, err := h.dispatcher.ReleaseManual(ctx, port.ReleaseManualCommand{
		AgentID:        req.GetAgentId(),
		ActorID:        caller.ActorID,
		IdempotencyKey: caller.IdempotencyKey,
	})
	if err != nil {
		return nil, mapError(err)
	}
	if updated, ok, _ := h.policies.ReconcileAgentByID(ctx, req.GetAgentId(), caller.ActorID); ok {
		assignment = updated
	}
	return &fleetrolloutv1.ReleaseManualOwnershipResponse{Assignment: toProtoAssignment(assignment)}, nil
}

// CreateDeployment validates inputs, freezes target_agent_ids, and triggers Restate fan-out.
func (h *Handler) CreateDeployment(ctx context.Context, req *fleetrolloutv1.CreateDeploymentRequest) (*fleetrolloutv1.CreateDeploymentResponse, error) {
	if req == nil {
		return nil, mapError(fmt.Errorf("%w: request is required", domain.ErrInvalidRequest))
	}
	caller, err := requireCallerContext(ctx, req.GetIdempotencyKey())
	if err != nil {
		return nil, err
	}
	if caller.IdempotencyKey == "" {
		return nil, mapError(fmt.Errorf("%w: idempotency_key is required", domain.ErrInvalidRequest))
	}
	var scheduledAt *time.Time
	if req.GetScheduledAt() != nil {
		t := req.GetScheduledAt().AsTime()
		scheduledAt = &t
	}
	res, err := h.deployments.Create(ctx, usecase.CreateDeploymentRequest{
		RevisionID:              req.GetRevisionId(),
		TargetAgentIDs:          req.GetTargetAgentIds(),
		ForceOverride:           req.GetForceOverride(),
		ActorID:                 caller.ActorID,
		IdempotencyKey:          caller.IdempotencyKey,
		TargetQuery:             req.GetTargetQuery(),
		CanaryPercent:           req.GetCanaryPercent(),
		Strategy:                req.GetStrategy(),
		ScheduledAt:             scheduledAt,
		AutoRollback:            req.GetAutoRollback(),
		WaveSize:                req.GetWaveSize(),
		FailureThresholdPercent: req.GetFailureThresholdPercent(),
	})
	if err != nil {
		return nil, mapError(err)
	}
	return &fleetrolloutv1.CreateDeploymentResponse{
		Deployment:   toProtoDeployment(res.Deployment),
		Deduplicated: res.Deduplicated,
	}, nil
}

// ListDeployments returns descending cursor-paginated deployment summaries.
func (h *Handler) ListDeployments(ctx context.Context, req *fleetrolloutv1.ListDeploymentsRequest) (*fleetrolloutv1.ListDeploymentsResponse, error) {
	if req == nil {
		req = &fleetrolloutv1.ListDeploymentsRequest{}
	}
	st, err := fromProtoDeploymentStatus(req.GetStatus())
	if err != nil {
		return nil, mapError(err)
	}
	page, err := h.deployments.List(ctx, port.DeploymentListQuery{
		Cursor:     req.GetCursor(),
		Limit:      int(req.GetLimit()),
		Status:     st,
		ConfigID:   req.GetConfigId(),
		RevisionID: req.GetRevisionId(),
	})
	if err != nil {
		return nil, mapError(err)
	}
	items := make([]*fleetrolloutv1.DeploymentSummaryItem, 0, len(page.Items))
	for _, dep := range page.Items {
		items = append(items, toProtoDeploymentSummaryItem(dep))
	}
	return &fleetrolloutv1.ListDeploymentsResponse{
		Items:      items,
		NextCursor: page.NextCursor,
	}, nil
}

// GetDeployment returns a deployment summary and wave status without embedding targets.
func (h *Handler) GetDeployment(ctx context.Context, req *fleetrolloutv1.GetDeploymentRequest) (*fleetrolloutv1.GetDeploymentResponse, error) {
	if req == nil {
		return nil, mapError(fmt.Errorf("%w: request is required", domain.ErrInvalidRequest))
	}
	dep, err := h.deployments.Get(ctx, req.GetDeploymentId())
	if err != nil {
		return nil, mapError(err)
	}
	return &fleetrolloutv1.GetDeploymentResponse{Deployment: toProtoDeployment(dep)}, nil
}

// ListDeploymentTargets returns cursor-paginated targets for a bulk deployment.
func (h *Handler) ListDeploymentTargets(ctx context.Context, req *fleetrolloutv1.ListDeploymentTargetsRequest) (*fleetrolloutv1.ListDeploymentTargetsResponse, error) {
	if req == nil {
		return nil, mapError(fmt.Errorf("%w: request is required", domain.ErrInvalidRequest))
	}
	targetState, err := fromProtoTargetState(req.GetState())
	if err != nil {
		return nil, mapError(err)
	}
	assignState, err := fromProtoAssignmentState(req.GetAssignmentState())
	if err != nil {
		return nil, mapError(err)
	}
	query := port.DeploymentTargetListQuery{
		DeploymentID:    req.GetDeploymentId(),
		Cursor:          req.GetCursor(),
		Limit:           int(req.GetLimit()),
		State:           targetState,
		AssignmentState: assignState,
	}
	if req.WaveIndex != nil {
		query.HasWaveIndex = true
		query.WaveIndex = int(req.GetWaveIndex())
	}
	page, err := h.deployments.ListTargets(ctx, query)
	if err != nil {
		return nil, mapError(err)
	}
	items := make([]*fleetrolloutv1.DeploymentTarget, 0, len(page.Items))
	for _, t := range page.Items {
		items = append(items, toProtoDeploymentTarget(t))
	}
	return &fleetrolloutv1.ListDeploymentTargetsResponse{
		Items:      items,
		NextCursor: page.NextCursor,
	}, nil
}

// ResumeDeployment transitions a PAUSED deployment back to IN_PROGRESS.
func (h *Handler) ResumeDeployment(ctx context.Context, req *fleetrolloutv1.ResumeDeploymentRequest) (*fleetrolloutv1.ResumeDeploymentResponse, error) {
	if req == nil {
		return nil, mapError(fmt.Errorf("%w: request is required", domain.ErrInvalidRequest))
	}
	caller, err := requireCallerContext(ctx, req.GetIdempotencyKey())
	if err != nil {
		return nil, err
	}
	if caller.IdempotencyKey == "" {
		return nil, mapError(fmt.Errorf("%w: idempotency_key is required", domain.ErrInvalidRequest))
	}
	dep, err := h.deployments.Resume(ctx, usecase.ResumeDeploymentRequest{
		DeploymentID:   req.GetDeploymentId(),
		ActorID:        caller.ActorID,
		IdempotencyKey: caller.IdempotencyKey,
	})
	if err != nil {
		return nil, mapError(err)
	}
	return &fleetrolloutv1.ResumeDeploymentResponse{Deployment: toProtoDeploymentSummaryItem(dep)}, nil
}

// CancelDeployment transitions a non-terminal deployment to CANCELLED.
func (h *Handler) CancelDeployment(ctx context.Context, req *fleetrolloutv1.CancelDeploymentRequest) (*fleetrolloutv1.CancelDeploymentResponse, error) {
	if req == nil {
		return nil, mapError(fmt.Errorf("%w: request is required", domain.ErrInvalidRequest))
	}
	caller, err := requireCallerContext(ctx, req.GetIdempotencyKey())
	if err != nil {
		return nil, err
	}
	if caller.IdempotencyKey == "" {
		return nil, mapError(fmt.Errorf("%w: idempotency_key is required", domain.ErrInvalidRequest))
	}
	dep, err := h.deployments.Cancel(ctx, usecase.CancelDeploymentRequest{
		DeploymentID:   req.GetDeploymentId(),
		ActorID:        caller.ActorID,
		IdempotencyKey: caller.IdempotencyKey,
	})
	if err != nil {
		return nil, mapError(err)
	}
	return &fleetrolloutv1.CancelDeploymentResponse{Deployment: toProtoDeploymentSummaryItem(dep)}, nil
}

// RollbackDeploymentTarget rolls back one target agent owned by the specified deployment.
func (h *Handler) RollbackDeploymentTarget(ctx context.Context, req *fleetrolloutv1.RollbackDeploymentTargetRequest) (*fleetrolloutv1.RollbackDeploymentTargetResponse, error) {
	if req == nil {
		return nil, mapError(fmt.Errorf("%w: request is required", domain.ErrInvalidRequest))
	}
	caller, err := requireCallerContext(ctx, req.GetIdempotencyKey())
	if err != nil {
		return nil, err
	}
	if caller.IdempotencyKey == "" {
		return nil, mapError(fmt.Errorf("%w: idempotency_key is required", domain.ErrInvalidRequest))
	}
	res, err := h.deployments.RollbackTarget(ctx, usecase.RollbackDeploymentTargetRequest{
		DeploymentID:   req.GetDeploymentId(),
		AgentID:        req.GetAgentId(),
		ActorID:        caller.ActorID,
		IdempotencyKey: caller.IdempotencyKey,
		AtomicAll:      req.GetAtomicAll(),
	})
	if err != nil {
		return nil, mapError(err)
	}
	return &fleetrolloutv1.RollbackDeploymentTargetResponse{
		DeploymentId: res.DeploymentID,
		AgentId:      res.AgentID,
		TargetState:  toProtoTargetState(res.TargetState),
		Assignment:   toProtoAssignment(res.Assignment),
	}, nil
}

func toProtoAssignment(a domain.Assignment) *fleetrolloutv1.Assignment {
	var effAt *timestamppb.Timestamp
	if !a.EffectiveAt.IsZero() {
		effAt = timestamppb.New(a.EffectiveAt)
	}
	return &fleetrolloutv1.Assignment{
		AgentId:            a.AgentID,
		EnrollmentId:       a.EnrollmentID,
		ManagedBy:          toProtoManagedBy(a.ManagedBy),
		OwnerId:            a.OwnerID,
		DesiredRevisionId:  a.DesiredRevisionID,
		DesiredHash:        a.DesiredHash,
		PreviousRevisionId: a.PreviousRevisionID,
		ReportedHash:       a.ReportedHash,
		EffectiveHash:      a.EffectiveHash,
		State:              toProtoState(a.DeriveState()),
		LastError:          a.LastError,
		UpdatedBy:          a.UpdatedBy,
		UpdatedAt:          timestamppb.New(a.UpdatedAt),
		EffectiveAt:        effAt,
	}
}

func toProtoManagedBy(m domain.ManagedBy) fleetrolloutv1.ManagedBy {
	switch m {
	case domain.ManagedByManual:
		return fleetrolloutv1.ManagedBy_MANAGED_BY_MANUAL
	case domain.ManagedByPolicy:
		return fleetrolloutv1.ManagedBy_MANAGED_BY_POLICY
	default:
		return fleetrolloutv1.ManagedBy_MANAGED_BY_UNSPECIFIED
	}
}

func toProtoState(s domain.AssignmentState) fleetrolloutv1.AssignmentState {
	switch s {
	case domain.AssignmentStatePending:
		return fleetrolloutv1.AssignmentState_ASSIGNMENT_STATE_PENDING
	case domain.AssignmentStateConverged:
		return fleetrolloutv1.AssignmentState_ASSIGNMENT_STATE_CONVERGED
	case domain.AssignmentStateError:
		return fleetrolloutv1.AssignmentState_ASSIGNMENT_STATE_ERROR
	default:
		return fleetrolloutv1.AssignmentState_ASSIGNMENT_STATE_UNSPECIFIED
	}
}

func toProtoDeploymentTarget(t domain.DeploymentTarget) *fleetrolloutv1.DeploymentTarget {
	return &fleetrolloutv1.DeploymentTarget{
		AgentId:            t.AgentID,
		Hostname:           t.Hostname,
		ManagedBy:          toProtoManagedBy(t.ManagedBy),
		State:              toProtoTargetState(t.State),
		AssignmentState:    toProtoState(t.AssignmentState),
		SkipReason:         t.SkipReason,
		PreviousRevisionId: t.PreviousRevisionID,
		CanRollback:        t.CanRollback,
		LastError:          t.LastError,
		UpdatedAt:          timestamppb.New(t.UpdatedAt),
		WaveIndex:          uint32(t.WaveIndex),
	}
}

func toProtoDeployment(d domain.Deployment) *fleetrolloutv1.Deployment {
	var schedAt *timestamppb.Timestamp
	if d.ScheduledAt != nil && !d.ScheduledAt.IsZero() {
		schedAt = timestamppb.New(*d.ScheduledAt)
	}
	return &fleetrolloutv1.Deployment{
		DeploymentId:    d.DeploymentID,
		RevisionId:      d.RevisionID,
		RevisionHash:    d.RevisionHash,
		ForceOverride:   d.ForceOverride,
		Status:          toProtoDeploymentStatus(d.Status),
		Summary:         toProtoDeploymentSummary(d.Summary),
		CreatedBy:       d.CreatedBy,
		CreatedAt:       timestamppb.New(d.CreatedAt),
		UpdatedAt:       timestamppb.New(d.UpdatedAt),
		Strategy:        d.Strategy,
		CanaryPercent:   d.CanaryPercent,
		ScheduledAt:     schedAt,
		CurrentWave:     uint32(d.CurrentWave),
		TotalWaves:      uint32(max(d.TotalWaves, 1)),
		PausedReason:    d.PausedReason,
		AutoRollback:    d.AutoRollback,
		ConfigId:        d.ConfigID,
		RevisionVersion: d.RevisionVersion,
	}
}

func toProtoDeploymentSummaryItem(d domain.Deployment) *fleetrolloutv1.DeploymentSummaryItem {
	var schedAt *timestamppb.Timestamp
	if d.ScheduledAt != nil && !d.ScheduledAt.IsZero() {
		schedAt = timestamppb.New(*d.ScheduledAt)
	}
	return &fleetrolloutv1.DeploymentSummaryItem{
		DeploymentId:    d.DeploymentID,
		RevisionId:      d.RevisionID,
		RevisionHash:    d.RevisionHash,
		ForceOverride:   d.ForceOverride,
		Status:          toProtoDeploymentStatus(d.Status),
		Summary:         toProtoDeploymentSummary(d.Summary),
		CreatedBy:       d.CreatedBy,
		CreatedAt:       timestamppb.New(d.CreatedAt),
		UpdatedAt:       timestamppb.New(d.UpdatedAt),
		Strategy:        d.Strategy,
		CanaryPercent:   d.CanaryPercent,
		ScheduledAt:     schedAt,
		CurrentWave:     uint32(d.CurrentWave),
		TotalWaves:      uint32(max(d.TotalWaves, 1)),
		PausedReason:    d.PausedReason,
		AutoRollback:    d.AutoRollback,
		ConfigId:        d.ConfigID,
		RevisionVersion: d.RevisionVersion,
	}
}

func toProtoDeploymentSummary(s domain.DeploymentSummary) *fleetrolloutv1.DeploymentSummary {
	return &fleetrolloutv1.DeploymentSummary{
		Total:      uint32(s.Total),
		Queued:     uint32(s.Queued),
		Dispatched: uint32(s.Dispatched),
		Skipped:    uint32(s.Skipped),
		Pending:    uint32(s.Pending),
		Converged:  uint32(s.Converged),
		Error:      uint32(s.Error),
	}
}

func toProtoDeploymentStatus(s domain.DeploymentStatus) fleetrolloutv1.DeploymentStatus {
	switch s {
	case domain.DeploymentStatusInProgress:
		return fleetrolloutv1.DeploymentStatus_DEPLOYMENT_STATUS_IN_PROGRESS
	case domain.DeploymentStatusCompleted:
		return fleetrolloutv1.DeploymentStatus_DEPLOYMENT_STATUS_COMPLETED
	case domain.DeploymentStatusCompletedWithFailures:
		return fleetrolloutv1.DeploymentStatus_DEPLOYMENT_STATUS_COMPLETED_WITH_FAILURES
	case domain.DeploymentStatusScheduled:
		return fleetrolloutv1.DeploymentStatus_DEPLOYMENT_STATUS_SCHEDULED
	case domain.DeploymentStatusPaused:
		return fleetrolloutv1.DeploymentStatus_DEPLOYMENT_STATUS_PAUSED
	case domain.DeploymentStatusRolledBack:
		return fleetrolloutv1.DeploymentStatus_DEPLOYMENT_STATUS_ROLLED_BACK
	case domain.DeploymentStatusCancelled:
		return fleetrolloutv1.DeploymentStatus_DEPLOYMENT_STATUS_CANCELLED
	default:
		return fleetrolloutv1.DeploymentStatus_DEPLOYMENT_STATUS_UNSPECIFIED
	}
}

func fromProtoDeploymentStatus(s fleetrolloutv1.DeploymentStatus) (domain.DeploymentStatus, error) {
	switch s {
	case fleetrolloutv1.DeploymentStatus_DEPLOYMENT_STATUS_UNSPECIFIED:
		return "", nil
	case fleetrolloutv1.DeploymentStatus_DEPLOYMENT_STATUS_IN_PROGRESS:
		return domain.DeploymentStatusInProgress, nil
	case fleetrolloutv1.DeploymentStatus_DEPLOYMENT_STATUS_COMPLETED:
		return domain.DeploymentStatusCompleted, nil
	case fleetrolloutv1.DeploymentStatus_DEPLOYMENT_STATUS_COMPLETED_WITH_FAILURES:
		return domain.DeploymentStatusCompletedWithFailures, nil
	case fleetrolloutv1.DeploymentStatus_DEPLOYMENT_STATUS_SCHEDULED:
		return domain.DeploymentStatusScheduled, nil
	case fleetrolloutv1.DeploymentStatus_DEPLOYMENT_STATUS_PAUSED:
		return domain.DeploymentStatusPaused, nil
	case fleetrolloutv1.DeploymentStatus_DEPLOYMENT_STATUS_ROLLED_BACK:
		return domain.DeploymentStatusRolledBack, nil
	case fleetrolloutv1.DeploymentStatus_DEPLOYMENT_STATUS_CANCELLED:
		return domain.DeploymentStatusCancelled, nil
	default:
		return "", fmt.Errorf("%w: unsupported deployment status", domain.ErrInvalidRequest)
	}
}

func fromProtoTargetState(s fleetrolloutv1.DeploymentTargetState) (domain.TargetState, error) {
	switch s {
	case fleetrolloutv1.DeploymentTargetState_DEPLOYMENT_TARGET_STATE_UNSPECIFIED:
		return "", nil
	case fleetrolloutv1.DeploymentTargetState_DEPLOYMENT_TARGET_STATE_QUEUED:
		return domain.TargetStateQueued, nil
	case fleetrolloutv1.DeploymentTargetState_DEPLOYMENT_TARGET_STATE_DISPATCHED:
		return domain.TargetStateDispatched, nil
	case fleetrolloutv1.DeploymentTargetState_DEPLOYMENT_TARGET_STATE_SKIPPED:
		return domain.TargetStateSkipped, nil
	default:
		return "", fmt.Errorf("%w: unsupported deployment target state", domain.ErrInvalidRequest)
	}
}

func fromProtoAssignmentState(s fleetrolloutv1.AssignmentState) (domain.AssignmentState, error) {
	switch s {
	case fleetrolloutv1.AssignmentState_ASSIGNMENT_STATE_UNSPECIFIED:
		return "", nil
	case fleetrolloutv1.AssignmentState_ASSIGNMENT_STATE_PENDING:
		return domain.AssignmentStatePending, nil
	case fleetrolloutv1.AssignmentState_ASSIGNMENT_STATE_CONVERGED:
		return domain.AssignmentStateConverged, nil
	case fleetrolloutv1.AssignmentState_ASSIGNMENT_STATE_ERROR:
		return domain.AssignmentStateError, nil
	default:
		return "", fmt.Errorf("%w: unsupported assignment state", domain.ErrInvalidRequest)
	}
}

func toProtoTargetState(s domain.TargetState) fleetrolloutv1.DeploymentTargetState {
	switch s {
	case domain.TargetStateQueued:
		return fleetrolloutv1.DeploymentTargetState_DEPLOYMENT_TARGET_STATE_QUEUED
	case domain.TargetStateDispatched:
		return fleetrolloutv1.DeploymentTargetState_DEPLOYMENT_TARGET_STATE_DISPATCHED
	case domain.TargetStateSkipped:
		return fleetrolloutv1.DeploymentTargetState_DEPLOYMENT_TARGET_STATE_SKIPPED
	default:
		return fleetrolloutv1.DeploymentTargetState_DEPLOYMENT_TARGET_STATE_UNSPECIFIED
	}
}
