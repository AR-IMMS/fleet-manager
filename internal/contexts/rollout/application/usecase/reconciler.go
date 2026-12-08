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
	Revisions port.RevisionReader
	Delivery  port.AgentDeliveryPort
	Store     port.AssignmentStore
	Now       func() time.Time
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

	compat, err := uc.Delivery.CheckLiveCompatibility(ctx, cmd.AgentID, rev.RequiredComponents)
	if err != nil {
		return domain.Assignment{}, port.RevisionSnapshot{}, err
	}
	if !compat.Live {
		return domain.Assignment{}, port.RevisionSnapshot{}, domain.ErrAgentOffline
	}
	if compat.OS != "" && compat.OS != "linux" {
		return domain.Assignment{}, port.RevisionSnapshot{}, domain.ErrNonLinuxRemoteConfig(compat.OS)
	}
	if !compat.Compatible {
		if compat.Reason == "RUNTIME_NOT_ELIGIBLE" {
			return domain.Assignment{}, port.RevisionSnapshot{}, domain.ErrAgentOffline
		}
		return domain.Assignment{}, port.RevisionSnapshot{}, formatIncompatibility(compat)
	}

	existing, err := uc.Store.GetByAgentID(ctx, cmd.AgentID)
	var existingPtr *domain.Assignment
	if err == nil {
		existingPtr = &existing
	} else if !errors.Is(err, domain.ErrAssignmentNotFound) {
		return domain.Assignment{}, port.RevisionSnapshot{}, err
	}

	assignment, err := domain.PrepareAssign(
		existingPtr,
		cmd.AgentID,
		compat.EnrollmentID,
		domain.RevisionTarget{RevisionID: rev.RevisionID, SHA256: rev.SHA256},
		managedBy,
		cmd.OwnerID,
		cmd.ActorID,
		uc.nowUTC(),
	)
	if err != nil {
		return domain.Assignment{}, port.RevisionSnapshot{}, err
	}
	if err := uc.Store.Upsert(ctx, assignment); err != nil {
		return domain.Assignment{}, port.RevisionSnapshot{}, err
	}
	return assignment, rev, nil
}

// DeliverAndMarkReceived pushes RemoteConfig over OpAMP and advances DESIRED -> RECEIVED.
func (uc AgentReconcilerUseCase) DeliverAndMarkReceived(ctx context.Context, assignment domain.Assignment, rev port.RevisionSnapshot) (domain.Assignment, error) {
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
	if err := uc.Store.Upsert(ctx, current); err != nil {
		return domain.Assignment{}, false, err
	}
	return current, true, nil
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
	}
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
