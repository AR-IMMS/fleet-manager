package usecase

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
)

// DriftReconcilerUseCase detects POLICY config drift via events or periodic sweep with circuit-breaker protection.
type DriftReconcilerUseCase struct {
	Store                  port.AssignmentStore
	Agents                 port.AgentDirectoryPort
	Reconciler             port.ReconcilerDispatcher
	Policies               PolicyUseCase
	MaxConsecutiveFailures int
	RetryBackoff           time.Duration
	Now                    func() time.Time
}

func (d DriftReconcilerUseCase) nowUTC() time.Time {
	if d.Now != nil {
		return d.Now().UTC()
	}
	return time.Now().UTC()
}

func (d DriftReconcilerUseCase) maxFailures() int {
	if d.MaxConsecutiveFailures <= 0 {
		return domain.DefaultMaxConsecutiveDriftFailures
	}
	return d.MaxConsecutiveFailures
}

func (d DriftReconcilerUseCase) retryBackoff() time.Duration {
	if d.RetryBackoff <= 0 {
		return domain.DefaultDriftRetryBackoff
	}
	return d.RetryBackoff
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

// OnAgentConnected re-evaluates enabled Policies for newly connected/updated Agents and heals any drifted POLICY assignment.
func (d DriftReconcilerUseCase) OnAgentConnected(ctx context.Context, agentID string) error {
	if ctx == nil || !domain.IsValidUUID(agentID) {
		return nil
	}
	if d.Agents != nil && d.Policies.Policies != nil {
		if live, ok := d.Agents.GetAgent(agentID); ok && live.ComponentsComplete {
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
	if !ok || !live.ComponentsComplete {
		return nil
	}
	if liveSessionDrifted(a, live) {
		_, rErr := d.reconcileDrifted(ctx, a, "reconnect-drift")
		return rErr
	}
	return nil
}

// RunPeriodicSweep checks all POLICY-managed assignments against live session hashes while skipping
// in-flight (DESIRED/RECEIVED/APPLYING/APPLIED), CONFLICT, and DRIFT_RECONCILE_HALTED states.
func (d DriftReconcilerUseCase) RunPeriodicSweep(ctx context.Context) (int, error) {
	if ctx == nil || d.Store == nil || d.Agents == nil || d.Reconciler == nil {
		return 0, nil
	}
	assignments, err := d.Store.ListPolicyManaged(ctx)
	if err != nil {
		return 0, err
	}
	now := d.nowUTC()
	reconciled := 0
	for _, a := range assignments {
		// Skip in-flight states, CONFLICT, and tripped circuit-breaker DRIFT_RECONCILE_HALTED.
		if slices.Contains([]domain.AssignmentState{
			domain.AssignmentStateDesired,
			domain.AssignmentStateReceived,
			domain.AssignmentStateApplying,
			domain.AssignmentStateApplied,
			domain.AssignmentStateConflict,
			domain.AssignmentStateDriftReconcileHalted,
		}, a.State) {
			continue
		}
		live, ok := d.Agents.GetAgent(a.AgentID)
		if !ok || !live.ComponentsComplete {
			continue
		}
		if a.State == domain.AssignmentStateFailed {
			if a.DriftFailures >= d.maxFailures() {
				continue
			}
			if !a.LastDriftAt.IsZero() && now.Sub(a.LastDriftAt) < d.retryBackoff() {
				continue
			}
			if ok, _ := d.reconcileDrifted(ctx, a, "periodic-retry"); ok {
				reconciled++
			}
			continue
		}
		if a.State == domain.AssignmentStateEffective && liveSessionDrifted(a, live) {
			if ok, _ := d.reconcileDrifted(ctx, a, "periodic-sweep"); ok {
				reconciled++
			}
		}
	}
	return reconciled, nil
}

func (d DriftReconcilerUseCase) reconcileDrifted(ctx context.Context, a domain.Assignment, reason string) (bool, error) {
	if a.ManagedBy != domain.ManagedByPolicy || a.State == domain.AssignmentStateDriftReconcileHalted {
		return false, nil
	}
	if a.DriftFailures >= d.maxFailures() {
		_, _ = d.Reconciler.RecordDriftFailure(ctx, port.RecordDriftFailureCommand{
			AgentID:      a.AgentID,
			OwnerID:      a.OwnerID,
			MaxFailures:  d.maxFailures(),
			ErrorMessage: "circuit breaker open",
			FailedAt:     d.nowUTC(),
		})
		return false, nil
	}
	_, err := d.Reconciler.Assign(ctx, port.AssignCommand{
		AgentID:        a.AgentID,
		RevisionID:     a.DesiredRevisionID,
		ManagedBy:      domain.ManagedByPolicy,
		OwnerID:        a.OwnerID,
		ActorID:        "drift-reconciler",
		DeferIfOffline: true,
		IdempotencyKey: fmt.Sprintf("drift-%s-%s-%d-%d", a.AgentID, a.DesiredRevisionID, a.DriftFailures, d.nowUTC().UnixNano()),
	})
	if err != nil {
		if !errors.Is(err, domain.ErrAgentOffline) && !errors.Is(err, domain.ErrOwnedByManual) {
			_, _ = d.Reconciler.RecordDriftFailure(ctx, port.RecordDriftFailureCommand{
				AgentID:      a.AgentID,
				OwnerID:      a.OwnerID,
				MaxFailures:  d.maxFailures(),
				ErrorMessage: err.Error(),
				FailedAt:     d.nowUTC(),
			})
		}
		return false, err
	}
	_ = reason
	return true, nil
}

func liveSessionDrifted(a domain.Assignment, live port.LiveAgent) bool {
	if a.DetectDrift(live.EffectiveConfigHashHex, live.ReportedConfigHashHex, false) {
		return true
	}
	// After initial OpAMP full-state + component handshake, a POLICY/EFFECTIVE agent whose
	// live lease reports no remote config hash and no matching effective hash lost local state.
	return a.ManagedBy == domain.ManagedByPolicy &&
		a.State == domain.AssignmentStateEffective &&
		a.DesiredHash != "" &&
		live.ComponentsComplete &&
		live.ReportedConfigHashHex == "" &&
		(live.EffectiveConfigHashHex == "" || live.EffectiveConfigHashHex != a.EffectiveHash)
}
