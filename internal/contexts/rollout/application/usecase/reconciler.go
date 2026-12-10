// Package usecase implements AgentReconciler orchestration for single-agent config rollout and rollback.
package usecase

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
)

// AgentReconcilerUseCase executes serialized single-agent assignment, status convergence,
// and rollback operations behind either Restate Virtual Object or DirectDispatcher.
type AgentReconcilerUseCase struct {
	Revisions                   port.RevisionReader
	Delivery                    port.AgentDeliveryPort
	Store                       port.AssignmentStore
	Deployments                 port.DeploymentStore
	MaxConsecutiveDriftFailures int
	Now                         func() time.Time
}

func (uc AgentReconcilerUseCase) nowUTC() time.Time {
	if uc.Now != nil {
		return uc.Now().UTC()
	}
	return time.Now().UTC()
}

// PrepareAndPersistDesired validates input, checks live lease compatibility, updates
// PreviousRevisionID safely, and writes DESIRED state before any OpAMP push.
func (uc AgentReconcilerUseCase) PrepareAndPersistDesired(ctx context.Context, cmd port.AssignCommand) (domain.Assignment, port.RevisionSnapshot, error) {
	if ctx == nil {
		return domain.Assignment{}, port.RevisionSnapshot{}, fmt.Errorf("%w: context is required", domain.ErrInvalidRequest)
	}
	if uc.Revisions == nil || uc.Delivery == nil || uc.Store == nil {
		return domain.Assignment{}, port.RevisionSnapshot{}, fmt.Errorf("%w: reconciler dependencies are incomplete", domain.ErrStoreUnavailable)
	}
	if !domain.IsValidUUID(cmd.AgentID) {
		return domain.Assignment{}, port.RevisionSnapshot{}, fmt.Errorf("%w: agent_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	if !domain.IsValidUUID(cmd.RevisionID) {
		return domain.Assignment{}, port.RevisionSnapshot{}, fmt.Errorf("%w: revision_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	if err := domain.ValidateActorID(cmd.ActorID); err != nil {
		return domain.Assignment{}, port.RevisionSnapshot{}, err
	}
	managedBy := cmd.ManagedBy
	if managedBy == "" {
		managedBy = domain.ManagedByManual
	}

	rev, err := uc.Revisions.GetValidatedRevision(ctx, cmd.RevisionID)
	if err != nil {
		return domain.Assignment{}, port.RevisionSnapshot{}, err
	}

	existing, err := uc.Store.GetByAgentID(ctx, cmd.AgentID)
	var existingPtr *domain.Assignment
	if err == nil {
		existingPtr = &existing
	} else if !errors.Is(err, domain.ErrAssignmentNotFound) {
		return domain.Assignment{}, port.RevisionSnapshot{}, err
	}
	if err := domain.CanOverrideManual(existingPtr, managedBy, cmd.ForceOverride); err != nil {
		return domain.Assignment{}, port.RevisionSnapshot{}, err
	}

	compat, err := uc.Delivery.CheckLiveCompatibility(ctx, cmd.AgentID, rev.RequiredComponents)
	if err != nil {
		return domain.Assignment{}, port.RevisionSnapshot{}, err
	}
	if !compat.Live || compat.Reason == "RUNTIME_NOT_ELIGIBLE" || (cmd.DeferIfOffline && compat.Reason == "INCOMPLETE_COMPONENTS") {
		return domain.Assignment{}, port.RevisionSnapshot{}, domain.ErrAgentOffline
	}
	if compat.OS != "" && compat.OS != "linux" && compat.OS != "windows" {
		return domain.Assignment{}, port.RevisionSnapshot{}, domain.ErrNonLinuxRemoteConfig(compat.OS)
	}
	if !compat.Compatible {
		return domain.Assignment{}, port.RevisionSnapshot{}, formatIncompatibility(compat)
	}

	assignment, err := domain.PrepareAssignWithOverride(
		existingPtr,
		cmd.AgentID,
		compat.EnrollmentID,
		domain.RevisionTarget{RevisionID: rev.RevisionID, SHA256: rev.SHA256},
		managedBy,
		cmd.OwnerID,
		cmd.ActorID,
		cmd.ForceOverride,
		uc.nowUTC(),
	)
	if err != nil {
		return domain.Assignment{}, port.RevisionSnapshot{}, err
	}
	if compat.LiveRemoteConfigStatus == "APPLIED" &&
		compat.LiveReportedHashHex == rev.SHA256 &&
		compat.LiveEffectiveHashHex != "" &&
		compat.LiveHealthy {
		assignment.MarkAlreadyEffective(compat.LiveReportedHashHex, compat.LiveEffectiveHashHex, uc.nowUTC())
	}
	if err := uc.Store.Upsert(ctx, assignment); err != nil {
		return domain.Assignment{}, port.RevisionSnapshot{}, err
	}
	assignment.Version++
	return assignment, rev, nil
}

// DeliverAndMarkReceived pushes RemoteConfig over OpAMP and advances DESIRED -> RECEIVED.
func (uc AgentReconcilerUseCase) DeliverAndMarkReceived(ctx context.Context, assignment domain.Assignment, rev port.RevisionSnapshot) (domain.Assignment, error) {
	if assignment.State == domain.AssignmentStateEffective &&
		assignment.DesiredHash == rev.SHA256 &&
		assignment.ReportedHash == rev.SHA256 &&
		assignment.EffectiveHash != "" {
		return assignment, nil
	}
	hashBytes, err := hex.DecodeString(rev.SHA256)
	if err != nil || len(hashBytes) != 32 {
		return assignment, fmt.Errorf("%w: invalid revision sha256 digest", domain.ErrInvalidRequest)
	}
	if err := uc.Delivery.PushRemoteConfig(ctx, assignment.AgentID, assignment.EnrollmentID, hashBytes, []byte(rev.RawYAML)); err != nil {
		return assignment, err
	}
	assignment.MarkReceived(uc.nowUTC())
	if err := uc.Store.Upsert(ctx, assignment); err != nil {
		return assignment, err
	}
	assignment.Version++
	return assignment, nil
}

// Assign prepares DESIRED state, pushes RemoteConfig, and records RECEIVED.
func (uc AgentReconcilerUseCase) Assign(ctx context.Context, cmd port.AssignCommand) (domain.Assignment, error) {
	assignment, rev, err := uc.PrepareAndPersistDesired(ctx, cmd)
	if err != nil {
		return domain.Assignment{}, err
	}
	return uc.DeliverAndMarkReceived(ctx, assignment, rev)
}

// ResolveRollbackRevision selects TargetRevisionID or falls back to PreviousRevisionID.
func (uc AgentReconcilerUseCase) ResolveRollbackRevision(ctx context.Context, cmd port.RollbackCommand) (port.AssignCommand, error) {
	if ctx == nil {
		return port.AssignCommand{}, fmt.Errorf("%w: context is required", domain.ErrInvalidRequest)
	}
	if uc.Store == nil {
		return port.AssignCommand{}, fmt.Errorf("%w: rollout store is not configured", domain.ErrStoreUnavailable)
	}
	if !domain.IsValidUUID(cmd.AgentID) {
		return port.AssignCommand{}, fmt.Errorf("%w: agent_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	if err := domain.ValidateActorID(cmd.ActorID); err != nil {
		return port.AssignCommand{}, err
	}
	if cmd.TargetRevisionID != "" && !domain.IsValidUUID(cmd.TargetRevisionID) {
		return port.AssignCommand{}, fmt.Errorf("%w: target_revision_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}

	current, err := uc.Store.GetByAgentID(ctx, cmd.AgentID)
	if err != nil {
		return port.AssignCommand{}, err
	}
	targetRevision := cmd.TargetRevisionID
	if targetRevision == "" {
		targetRevision = current.PreviousRevisionID
	}
	if targetRevision == "" {
		return port.AssignCommand{}, domain.ErrNoPreviousRevision
	}
	managedBy := current.ManagedBy
	if managedBy == "" {
		managedBy = domain.ManagedByManual
	}
	return port.AssignCommand{
		AgentID:        cmd.AgentID,
		RevisionID:     targetRevision,
		ManagedBy:      managedBy,
		OwnerID:        cmd.ActorID,
		ActorID:        cmd.ActorID,
		IdempotencyKey: cmd.IdempotencyKey,
	}, nil
}

// Rollback restores PreviousRevisionID (or an explicit target revision) through Assign.
func (uc AgentReconcilerUseCase) Rollback(ctx context.Context, cmd port.RollbackCommand) (domain.Assignment, error) {
	assignCmd, err := uc.ResolveRollbackRevision(ctx, cmd)
	if err != nil {
		return domain.Assignment{}, err
	}
	return uc.Assign(ctx, assignCmd)
}

// OnAgentStatus applies an incoming OpAMP RemoteConfigStatus/EffectiveConfig/Health event.
func (uc AgentReconcilerUseCase) OnAgentStatus(ctx context.Context, n port.StatusNotification) (domain.Assignment, bool, error) {
	if ctx == nil || uc.Store == nil {
		return domain.Assignment{}, false, fmt.Errorf("%w: reconciler store is required", domain.ErrStoreUnavailable)
	}
	if !domain.IsValidUUID(n.AgentID) {
		return domain.Assignment{}, false, nil
	}
	current, err := uc.Store.GetByAgentID(ctx, n.AgentID)
	if err != nil {
		if errors.Is(err, domain.ErrAssignmentNotFound) {
			return domain.Assignment{}, false, nil
		}
		return domain.Assignment{}, false, err
	}
	if !current.ApplyStatusReport(n.Report) {
		return current, false, nil
	}
	if current.ManagedBy == domain.ManagedByPolicy && current.State == domain.AssignmentStateFailed {
		current.RecordDriftFailure(uc.MaxConsecutiveDriftFailures, current.LastError, uc.nowUTC())
	}
	if err := uc.Store.Upsert(ctx, current); err != nil {
		return domain.Assignment{}, false, err
	}
	current.Version++
	uc.syncDeploymentStatus(ctx, current)
	return current, true, nil
}

func (uc AgentReconcilerUseCase) syncDeploymentStatus(ctx context.Context, current domain.Assignment) {
	if uc.Deployments == nil || current.ManagedBy != domain.ManagedByDeployment || current.OwnerID == "" {
		return
	}
	var targetState domain.TargetState
	switch current.State {
	case domain.AssignmentStateEffective:
		targetState = domain.TargetStateEffective
	case domain.AssignmentStateFailed:
		targetState = domain.TargetStateFailed
	default:
		return
	}
	_, _, _ = uc.Deployments.UpdateTarget(ctx, current.OwnerID, current.AgentID, port.DeploymentTargetUpdate{
		State:              targetState,
		ManagedBy:          domain.ManagedByDeployment,
		LastError:          current.LastError,
		UpdatedAt:          current.UpdatedAt,
		OnlyIfRevisionHash: current.DesiredHash,
	})
}

// OnAgentConnected resumes pending-offline Deployment targets when an Agent reconnects,
// superseding any older pending deployments for the same Agent.
func (uc AgentReconcilerUseCase) OnAgentConnected(ctx context.Context, n port.AgentConnectedNotification) (bool, error) {
	if ctx == nil || uc.Store == nil {
		return false, fmt.Errorf("%w: reconciler store is required", domain.ErrStoreUnavailable)
	}
	if uc.Deployments == nil || !domain.IsValidUUID(n.AgentID) {
		return false, nil
	}
	pendingDeps, err := uc.Deployments.FindPendingOfflineByAgentID(ctx, n.AgentID)
	if err != nil {
		return false, err
	}
	if len(pendingDeps) == 0 {
		return false, nil
	}

	now := uc.nowUTC()
	latest := pendingDeps[0]
	for _, older := range pendingDeps[1:] {
		_, _, err := uc.Deployments.UpdateTarget(ctx, older.DeploymentID, n.AgentID, port.DeploymentTargetUpdate{
			State:              domain.TargetStateSkipped,
			SkipReason:         domain.SkipReasonSupersededByNewerDeployment,
			UpdatedAt:          now,
			OnlyIfCurrentState: domain.TargetStatePendingOffline,
		})
		if err != nil && !errors.Is(err, domain.ErrDeploymentNotFound) && !errors.Is(err, domain.ErrDeploymentTargetNotFound) {
			return false, err
		}
	}

	assignment, assignErr := uc.Assign(ctx, port.AssignCommand{
		AgentID:        n.AgentID,
		RevisionID:     latest.RevisionID,
		ManagedBy:      domain.ManagedByDeployment,
		OwnerID:        latest.DeploymentID,
		ActorID:        latest.CreatedBy,
		ForceOverride:  latest.ForceOverride,
		DeferIfOffline: true,
		IdempotencyKey: fmt.Sprintf("dep-reconnect-%s-%s-%s", latest.DeploymentID, n.AgentID, n.EnrollmentID),
	})
	if errors.Is(assignErr, domain.ErrAgentOffline) {
		// Keep PENDING_OFFLINE (e.g., Message 1 arrived before Message 2 AvailableComponents).
		return false, nil
	}
	update := classifyTargetAssignOutcome(assignment, assignErr, now)
	update.OnlyIfCurrentState = domain.TargetStatePendingOffline
	_, updated, err := uc.Deployments.UpdateTarget(ctx, latest.DeploymentID, n.AgentID, update)
	if err != nil && !errors.Is(err, domain.ErrDeploymentNotFound) && !errors.Is(err, domain.ErrDeploymentTargetNotFound) {
		return false, err
	}
	return updated, nil
}

// ReleaseManual releases MANUAL ownership lock on an existing Assignment.
func (uc AgentReconcilerUseCase) ReleaseManual(ctx context.Context, cmd port.ReleaseManualCommand) (domain.Assignment, error) {
	if ctx == nil || uc.Store == nil {
		return domain.Assignment{}, fmt.Errorf("%w: reconciler store is required", domain.ErrStoreUnavailable)
	}
	if !domain.IsValidUUID(cmd.AgentID) {
		return domain.Assignment{}, fmt.Errorf("%w: agent_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	current, err := uc.Store.GetByAgentID(ctx, cmd.AgentID)
	if err != nil {
		return domain.Assignment{}, err
	}
	changed, err := current.ReleaseManual(cmd.ActorID, uc.nowUTC())
	if err != nil {
		return domain.Assignment{}, err
	}
	if changed {
		if err := uc.Store.Upsert(ctx, current); err != nil {
			return domain.Assignment{}, err
		}
		current.Version++
	}
	return current, nil
}

// MarkConflict transitions a non-MANUAL assignment into CONFLICT fail-safe without sending RemoteConfig.
func (uc AgentReconcilerUseCase) MarkConflict(ctx context.Context, cmd port.MarkConflictCommand) (domain.Assignment, error) {
	if ctx == nil || uc.Store == nil {
		return domain.Assignment{}, fmt.Errorf("%w: reconciler store is required", domain.ErrStoreUnavailable)
	}
	if !domain.IsValidUUID(cmd.AgentID) {
		return domain.Assignment{}, fmt.Errorf("%w: agent_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	current, err := uc.Store.GetByAgentID(ctx, cmd.AgentID)
	if err != nil {
		if !errors.Is(err, domain.ErrAssignmentNotFound) {
			return domain.Assignment{}, err
		}
		current = domain.Assignment{
			AgentID:      cmd.AgentID,
			EnrollmentID: cmd.EnrollmentID,
		}
	}
	if current.ManagedBy == domain.ManagedByManual {
		return current, domain.ErrOwnedByManual
	}
	if current.EnrollmentID == "" {
		current.EnrollmentID = cmd.EnrollmentID
	}
	current.MarkConflict(cmd.OwnerID, cmd.ConflictError, cmd.ActorID, uc.nowUTC())
	if err := uc.Store.Upsert(ctx, current); err != nil {
		return domain.Assignment{}, err
	}
	current.Version++
	return current, nil
}

// RecordDriftFailure records a POLICY drift failure inside the serialized per-agent lane,
// refusing to overwrite MANUAL, DEPLOYMENT, or reassigned POLICY ownership.
func (uc AgentReconcilerUseCase) RecordDriftFailure(ctx context.Context, cmd port.RecordDriftFailureCommand) (domain.Assignment, error) {
	if ctx == nil || uc.Store == nil {
		return domain.Assignment{}, fmt.Errorf("%w: reconciler store is required", domain.ErrStoreUnavailable)
	}
	if !domain.IsValidUUID(cmd.AgentID) {
		return domain.Assignment{}, fmt.Errorf("%w: agent_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	current, err := uc.Store.GetByAgentID(ctx, cmd.AgentID)
	if err != nil {
		if errors.Is(err, domain.ErrAssignmentNotFound) {
			return domain.Assignment{}, nil
		}
		return domain.Assignment{}, err
	}
	if current.ManagedBy == domain.ManagedByManual {
		return current, domain.ErrOwnedByManual
	}
	if current.ManagedBy != domain.ManagedByPolicy {
		return current, nil
	}
	if cmd.OwnerID != "" && current.OwnerID != cmd.OwnerID {
		return current, nil
	}
	if current.State == domain.AssignmentStateDriftReconcileHalted {
		return current, nil
	}
	maxFailures := cmd.MaxFailures
	if maxFailures <= 0 {
		maxFailures = uc.MaxConsecutiveDriftFailures
	}
	failedAt := cmd.FailedAt.UTC()
	if failedAt.IsZero() {
		failedAt = uc.nowUTC()
	}
	current.RecordDriftFailure(maxFailures, cmd.ErrorMessage, failedAt)
	if err := uc.Store.Upsert(ctx, current); err != nil {
		return domain.Assignment{}, err
	}
	current.Version++
	return current, nil
}

// ResetDriftFailures clears drift failure counters for a POLICY-owned Assignment inside the
// serialized per-agent lane, refusing to overwrite MANUAL, DEPLOYMENT, or another Policy's ownership.
func (uc AgentReconcilerUseCase) ResetDriftFailures(ctx context.Context, cmd port.ResetDriftFailuresCommand) (domain.Assignment, error) {
	if ctx == nil || uc.Store == nil {
		return domain.Assignment{}, fmt.Errorf("%w: reconciler store is required", domain.ErrStoreUnavailable)
	}
	if !domain.IsValidUUID(cmd.AgentID) {
		return domain.Assignment{}, fmt.Errorf("%w: agent_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	current, err := uc.Store.GetByAgentID(ctx, cmd.AgentID)
	if err != nil {
		if errors.Is(err, domain.ErrAssignmentNotFound) {
			return domain.Assignment{}, nil
		}
		return domain.Assignment{}, err
	}
	if current.ManagedBy != domain.ManagedByPolicy {
		return current, nil
	}
	if cmd.PolicyID != "" && current.OwnerID != cmd.PolicyID {
		return current, nil
	}
	if current.State != domain.AssignmentStateDriftReconcileHalted && current.DriftFailures == 0 {
		return current, nil
	}
	current.ResetDriftFailures()
	if current.State == domain.AssignmentStateDriftReconcileHalted {
		current.State = domain.AssignmentStateDesired
		current.LastError = ""
	}
	current.UpdatedAt = uc.nowUTC()
	if err := uc.Store.Upsert(ctx, current); err != nil {
		return domain.Assignment{}, err
	}
	current.Version++
	return current, nil
}

// GetAssignment reads the current Assignment for an Agent.
func (uc AgentReconcilerUseCase) GetAssignment(ctx context.Context, agentID string) (domain.Assignment, error) {
	if ctx == nil {
		return domain.Assignment{}, fmt.Errorf("%w: context is required", domain.ErrInvalidRequest)
	}
	if uc.Store == nil {
		return domain.Assignment{}, fmt.Errorf("%w: rollout store is not configured", domain.ErrStoreUnavailable)
	}
	if !domain.IsValidUUID(agentID) {
		return domain.Assignment{}, fmt.Errorf("%w: agent_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	return uc.Store.GetByAgentID(ctx, agentID)
}

func formatIncompatibility(c port.CompatibilityCheck) error {
	if len(c.Missing) == 0 {
		return fmt.Errorf("%w: %s", domain.ErrIncompatibleRuntime, c.Reason)
	}
	parts := make([]string, 0, len(c.Missing))
	for _, m := range c.Missing {
		parts = append(parts, m.Kind+"/"+m.Type)
	}
	return fmt.Errorf("%w: %s (%s)", domain.ErrIncompatibleRuntime, c.Reason, strings.Join(parts, ", "))
}
