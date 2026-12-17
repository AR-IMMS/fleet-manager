package usecase

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
)

// DriftReconcilerUseCase reconciles PENDING assignments and heals drifted POLICY assignments.
type DriftReconcilerUseCase struct {
	Store      port.AssignmentStore
	Agents     port.AgentDirectoryPort
	Reconciler port.ReconcilerDispatcher
	Policies   PolicyUseCase
	Audit      func(ctx context.Context, action, resourceType, resourceID string, details map[string]string)
	Now        func() time.Time
}

func (d DriftReconcilerUseCase) nowUTC() time.Time {
	if d.Now != nil {
		return d.Now().UTC()
	}
	return time.Now().UTC()
}

// OnStatusObserved triggers drift reconciliation immediately when a POLICY assignment diverges on OpAMP status/EffectiveConfig.
func (d DriftReconcilerUseCase) OnStatusObserved(ctx context.Context, n port.StatusNotification) (bool, error) {
	if ctx == nil || d.Store == nil || d.Reconciler == nil || !domain.IsValidUUID(n.AgentID) {
		return false, nil
	}
	a, err := d.Store.GetByAgentID(ctx, n.AgentID)
	if err != nil {
		if errors.Is(err, domain.ErrAssignmentNotFound) {
			return false, nil
		}
		return false, err
	}
	if !a.DetectDrift(n.Report.EffectiveConfigHashHex, n.Report.ReportedHashHex, n.Report.HasRemoteConfigStatus) {
		return false, nil
	}
	return d.reconcileDrifted(ctx, a, "opamp-status-drift")
}

// OnAgentConnected re-evaluates enabled Policies for newly connected Agents and pushes any PENDING or drifted assignment.
func (d DriftReconcilerUseCase) OnAgentConnected(ctx context.Context, agentID string) error {
	if ctx == nil || !domain.IsValidUUID(agentID) {
		return nil
	}
	if d.Agents != nil && d.Policies.Policies != nil {
		if live, ok := d.Agents.GetAgent(agentID); ok && live.Online && live.ComponentsComplete {
			_, _ = d.Policies.EvaluateForAgent(ctx, live, "policy-connect-hook")
		}
	}
	if d.Store == nil || d.Agents == nil || d.Reconciler == nil {
		return nil
	}
	a, err := d.Store.GetByAgentID(ctx, agentID)
	if err != nil {
		return nil
	}
	live, ok := d.Agents.GetAgent(agentID)
	if !ok || !live.Online || !live.ComponentsComplete {
		return nil
	}
	if a.DeriveState() == domain.AssignmentStatePending || liveSessionDrifted(a, live) {
		_, rErr := d.pushAssignment(ctx, a, "reconnect-reconcile")
		return rErr
	}
	return nil
}

// RunPeriodicSweep reconciles PENDING assignments and heals drifted POLICY assignments for live Agents.
func (d DriftReconcilerUseCase) RunPeriodicSweep(ctx context.Context) (int, error) {
	if ctx == nil || d.Store == nil || d.Agents == nil || d.Reconciler == nil {
		return 0, nil
	}
	pending, err := d.Store.ListPending(ctx)
	if err != nil {
		return 0, err
	}
	policyManaged, err := d.Store.ListPolicyManaged(ctx)
	if err != nil {
		return 0, err
	}

	seen := make(map[string]struct{}, len(pending)+len(policyManaged))
	candidates := make([]domain.Assignment, 0, len(pending)+len(policyManaged))
	for _, a := range pending {
		seen[a.AgentID] = struct{}{}
		candidates = append(candidates, a)
	}
	for _, a := range policyManaged {
		if _, exists := seen[a.AgentID]; !exists {
			seen[a.AgentID] = struct{}{}
			candidates = append(candidates, a)
		}
	}

	var liveByID map[string]port.LiveAgent
	if batch, ok := d.Agents.(port.BatchAgentDirectoryPort); ok && len(candidates) > 0 {
		candidateIDs := make([]string, 0, len(candidates))
		for _, a := range candidates {
			candidateIDs = append(candidateIDs, a.AgentID)
		}
		liveByID = batch.GetAgentsByIDs(ctx, candidateIDs)
	}

	reconciled := 0
	for _, a := range candidates {
		var (
			live port.LiveAgent
			ok   bool
		)
		if liveByID != nil {
			live, ok = liveByID[a.AgentID]
		} else {
			live, ok = d.Agents.GetAgent(a.AgentID)
		}
		if !ok || !live.Online || !live.ComponentsComplete {
			continue
		}
		state := a.DeriveState()
		if state == domain.AssignmentStatePending || (state == domain.AssignmentStateConverged && liveSessionDrifted(a, live)) {
			if pushed, _ := d.pushAssignment(ctx, a, "periodic-sweep"); pushed {
				reconciled++
			}
		}
	}
	return reconciled, nil
}

func (d DriftReconcilerUseCase) reconcileDrifted(ctx context.Context, a domain.Assignment, reason string) (bool, error) {
	if a.ManagedBy != domain.ManagedByPolicy {
		return false, nil
	}
	return d.pushAssignment(ctx, a, reason)
}

func (d DriftReconcilerUseCase) pushAssignment(ctx context.Context, a domain.Assignment, reason string) (bool, error) {
	managedBy := a.ManagedBy
	if managedBy == "" {
		managedBy = domain.ManagedByManual
	}
	_, err := d.Reconciler.Assign(ctx, port.AssignCommand{
		AgentID:        a.AgentID,
		RevisionID:     a.DesiredRevisionID,
		ManagedBy:      managedBy,
		OwnerID:        a.OwnerID,
		ActorID:        "drift-reconciler",
		ForceOverride:  managedBy == domain.ManagedByManual,
		DeferIfOffline: true,
		IdempotencyKey: fmt.Sprintf("drift-%s-%s-%d", a.AgentID, a.DesiredRevisionID, d.nowUTC().UnixNano()),
	})
	if err != nil {
		return false, err
	}
	if d.Audit != nil {
		d.Audit(ctx, "fleet.drift.healed", "fleet.assignment", a.AgentID, map[string]string{
			"reason":              reason,
			"desired_revision_id": a.DesiredRevisionID,
			"managed_by":          string(managedBy),
		})
	}
	return true, nil
}

func liveSessionDrifted(a domain.Assignment, live port.LiveAgent) bool {
	if a.DetectDrift(live.EffectiveConfigHashHex, live.ReportedConfigHashHex, false) {
		return true
	}
	// After initial OpAMP full-state + component handshake, a POLICY/CONVERGED agent whose
	// live lease reports no remote config hash and no matching effective hash lost local state.
	return a.ManagedBy == domain.ManagedByPolicy &&
		a.DeriveState() == domain.AssignmentStateConverged &&
		a.DesiredHash != "" &&
		live.ComponentsComplete &&
		live.ReportedConfigHashHex == "" &&
		(live.EffectiveConfigHashHex == "" || live.EffectiveConfigHashHex != a.EffectiveHash)
}
