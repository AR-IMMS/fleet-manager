// Package restate exposes the AgentReconciler Restate Virtual Object keyed by agent_id.
package restate

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
	"github.com/AR-IMMS/fleet-manager/internal/shared/brancherr"
	sdk "github.com/restatedev/sdk-go"
)

const (
	ObjectName = "AgentReconciler"
	stateKey   = "assignment"
)

type preparedAssignment struct {
	Assignment domain.Assignment     `json:"assignment"`
	Revision   port.RevisionSnapshot `json:"revision"`
}

// StatusAck acknowledges an OnAgentStatus event processed by AgentReconciler.
type StatusAck struct {
	Updated bool   `json:"updated"`
	State   string `json:"state"`
}

// StateSnapshot mirrors key convergence metadata inside Restate Virtual Object state.
type StateSnapshot struct {
	AgentID           string    `json:"agent_id"`
	DesiredRevisionID string    `json:"desired_revision_id"`
	DesiredHash       string    `json:"desired_hash"`
	ReportedHash      string    `json:"reported_hash,omitempty"`
	EffectiveHash     string    `json:"effective_hash,omitempty"`
	State             string    `json:"state"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// AgentReconcilerObject serializes single-agent config operations per agent_id key.
// It is intentionally callable via internal Restate ingress so gRPC handlers and
// OpAMP status observers share one serialized concurrency lane per Agent.
type AgentReconcilerObject struct {
	uc usecase.AgentReconcilerUseCase
}

// NewAgentReconcilerObject validates dependencies and constructs the Virtual Object.
func NewAgentReconcilerObject(uc usecase.AgentReconcilerUseCase) (*AgentReconcilerObject, error) {
	if uc.Revisions == nil || uc.Delivery == nil || uc.Store == nil {
		return nil, fmt.Errorf("AgentReconciler dependencies are incomplete")
	}
	return &AgentReconcilerObject{uc: uc}, nil
}

// Definition registers AgentReconciler as a Restate Virtual Object.
func (o *AgentReconcilerObject) Definition() sdk.ServiceDefinition {
	return sdk.NewObject(ObjectName).
		Handler("Assign", sdk.NewObjectHandler(o.Assign)).
		Handler("OnAgentStatus", sdk.NewObjectHandler(o.OnAgentStatus)).
		Handler("OnAgentConnected", sdk.NewObjectHandler(o.OnAgentConnected)).
		Handler("Rollback", sdk.NewObjectHandler(o.Rollback)).
		Handler("ReleaseManual", sdk.NewObjectHandler(o.ReleaseManual)).
		Handler("MarkConflict", sdk.NewObjectHandler(o.MarkConflict)).
		Handler("RecordDriftFailure", sdk.NewObjectHandler(o.RecordDriftFailure)).
		Handler("ResetDriftFailures", sdk.NewObjectHandler(o.ResetDriftFailures)).
		Handler("GetState", sdk.NewObjectSharedHandler(o.GetState))
}

// Assign prepares DESIRED state in MongoDB, delivers RemoteConfig over OpAMP, and updates RECEIVED.
func (o *AgentReconcilerObject) Assign(ctx sdk.ObjectContext, cmd port.AssignCommand) (domain.Assignment, error) {
	cmd.AgentID = sdk.Key(ctx)
	prep, err := sdk.Run(ctx, func(runCtx sdk.RunContext) (preparedAssignment, error) {
		a, rev, prepErr := o.uc.PrepareAndPersistDesired(runCtx, cmd)
		if prepErr != nil {
			return preparedAssignment{}, mapError(prepErr)
		}
		return preparedAssignment{Assignment: a, Revision: rev}, nil
	})
	if err != nil {
		return domain.Assignment{}, err
	}

	delivered, err := sdk.Run(ctx, func(runCtx sdk.RunContext) (domain.Assignment, error) {
		res, delErr := o.uc.DeliverAndMarkReceived(runCtx, prep.Assignment, prep.Revision)
		if delErr != nil {
			return domain.Assignment{}, mapError(delErr)
		}
		return res, nil
	})
	if err != nil {
		return domain.Assignment{}, err
	}
	sdk.Set(ctx, stateKey, toStateSnapshot(delivered))
	return delivered, nil
}

// OnAgentStatus applies an incoming OpAMP RemoteConfigStatus/EffectiveConfig/Health event.
func (o *AgentReconcilerObject) OnAgentStatus(ctx sdk.ObjectContext, n port.StatusNotification) (StatusAck, error) {
	n.AgentID = sdk.Key(ctx)
	type outcome struct {
		Assignment domain.Assignment `json:"assignment"`
		Updated    bool              `json:"updated"`
	}
	res, err := sdk.Run(ctx, func(runCtx sdk.RunContext) (outcome, error) {
		a, updated, ucErr := o.uc.OnAgentStatus(runCtx, n)
		if ucErr != nil {
			return outcome{}, mapError(ucErr)
		}
		return outcome{Assignment: a, Updated: updated}, nil
	})
	if err != nil {
		return StatusAck{}, err
	}
	if res.Updated {
		sdk.Set(ctx, stateKey, toStateSnapshot(res.Assignment))
	}
	return StatusAck{Updated: res.Updated, State: string(res.Assignment.State)}, nil
}

// OnAgentConnected resumes pending-offline Deployment targets when an Agent connects or finishes inventory.
func (o *AgentReconcilerObject) OnAgentConnected(ctx sdk.ObjectContext, n port.AgentConnectedNotification) (StatusAck, error) {
	n.AgentID = sdk.Key(ctx)
	resumed, err := sdk.Run(ctx, func(runCtx sdk.RunContext) (bool, error) {
		ok, ucErr := o.uc.OnAgentConnected(runCtx, n)
		if ucErr != nil {
			return false, mapError(ucErr)
		}
		return ok, nil
	})
	if err != nil {
		return StatusAck{}, err
	}
	return StatusAck{Updated: resumed}, nil
}

// Rollback restores previous_revision_id or an explicit target revision.
func (o *AgentReconcilerObject) Rollback(ctx sdk.ObjectContext, cmd port.RollbackCommand) (domain.Assignment, error) {
	cmd.AgentID = sdk.Key(ctx)
	assignCmd, err := sdk.Run(ctx, func(runCtx sdk.RunContext) (port.AssignCommand, error) {
		resolved, resErr := o.uc.ResolveRollbackRevision(runCtx, cmd)
		if resErr != nil {
			return port.AssignCommand{}, mapError(resErr)
		}
		return resolved, nil
	})
	if err != nil {
		return domain.Assignment{}, err
	}
	return o.Assign(ctx, assignCmd)
}

// ReleaseManual clears MANUAL ownership lock so Policy reconciliation can take over later.
func (o *AgentReconcilerObject) ReleaseManual(ctx sdk.ObjectContext, cmd port.ReleaseManualCommand) (domain.Assignment, error) {
	cmd.AgentID = sdk.Key(ctx)
	res, err := sdk.Run(ctx, func(runCtx sdk.RunContext) (domain.Assignment, error) {
		a, relErr := o.uc.ReleaseManual(runCtx, cmd)
		if relErr != nil {
			return domain.Assignment{}, mapError(relErr)
		}
		return a, nil
	})
	if err != nil {
		return domain.Assignment{}, err
	}
	sdk.Set(ctx, stateKey, toStateSnapshot(res))
	return res, nil
}

// MarkConflict transitions a non-MANUAL assignment into CONFLICT fail-safe without sending RemoteConfig.
func (o *AgentReconcilerObject) MarkConflict(ctx sdk.ObjectContext, cmd port.MarkConflictCommand) (domain.Assignment, error) {
	cmd.AgentID = sdk.Key(ctx)
	res, err := sdk.Run(ctx, func(runCtx sdk.RunContext) (domain.Assignment, error) {
		a, markErr := o.uc.MarkConflict(runCtx, cmd)
		if markErr != nil {
			return domain.Assignment{}, mapError(markErr)
		}
		return a, nil
	})
	if err != nil {
		return domain.Assignment{}, err
	}
	sdk.Set(ctx, stateKey, toStateSnapshot(res))
	return res, nil
}

// RecordDriftFailure records a POLICY drift failure inside the serialized AgentReconciler lane.
func (o *AgentReconcilerObject) RecordDriftFailure(ctx sdk.ObjectContext, cmd port.RecordDriftFailureCommand) (domain.Assignment, error) {
	cmd.AgentID = sdk.Key(ctx)
	res, err := sdk.Run(ctx, func(runCtx sdk.RunContext) (domain.Assignment, error) {
		a, recErr := o.uc.RecordDriftFailure(runCtx, cmd)
		if recErr != nil {
			return domain.Assignment{}, mapError(recErr)
		}
		return a, nil
	})
	if err != nil {
		return domain.Assignment{}, err
	}
	if res.AgentID != "" {
		sdk.Set(ctx, stateKey, toStateSnapshot(res))
	}
	return res, nil
}

// ResetDriftFailures clears drift failure counters for a POLICY-owned Assignment inside the serialized lane.
func (o *AgentReconcilerObject) ResetDriftFailures(ctx sdk.ObjectContext, cmd port.ResetDriftFailuresCommand) (domain.Assignment, error) {
	cmd.AgentID = sdk.Key(ctx)
	res, err := sdk.Run(ctx, func(runCtx sdk.RunContext) (domain.Assignment, error) {
		a, resetErr := o.uc.ResetDriftFailures(runCtx, cmd)
		if resetErr != nil {
			return domain.Assignment{}, mapError(resetErr)
		}
		return a, nil
	})
	if err != nil {
		return domain.Assignment{}, err
	}
	if res.AgentID != "" {
		sdk.Set(ctx, stateKey, toStateSnapshot(res))
	}
	return res, nil
}

// GetState reads mirrored convergence state without hitting MongoDB directly.
func (o *AgentReconcilerObject) GetState(ctx sdk.ObjectSharedContext, _ struct{}) (StateSnapshot, error) {
	snap, err := sdk.Get[StateSnapshot](ctx, stateKey)
	if err != nil {
		return StateSnapshot{}, err
	}
	return snap, nil
}

func toStateSnapshot(a domain.Assignment) StateSnapshot {
	return StateSnapshot{
		AgentID:           a.AgentID,
		DesiredRevisionID: a.DesiredRevisionID,
		DesiredHash:       a.DesiredHash,
		ReportedHash:      a.ReportedHash,
		EffectiveHash:     a.EffectiveHash,
		State:             string(a.State),
		UpdatedAt:         a.UpdatedAt,
	}
}

func mapError(err error) error {
	if err == nil {
		return nil
	}
	var be *brancherr.BranchError
	if errors.As(err, &be) && be != nil && strings.Contains(be.Tag, "G02-P05-NonLinuxRemoteConfig") {
		return sdk.ToTerminalError(fmt.Errorf("[ROLLOUT:NON_LINUX] %s", be.Message), sdk.WithErrorCode(412))
	}
	switch {
	case errors.Is(err, domain.ErrAssignmentNotFound):
		return sdk.ToTerminalError(fmt.Errorf("[ROLLOUT:ASSIGNMENT_NOT_FOUND] %s", err.Error()), sdk.WithErrorCode(404))
	case errors.Is(err, domain.ErrRevisionNotFound):
		return sdk.ToTerminalError(fmt.Errorf("[ROLLOUT:REVISION_NOT_FOUND] %s", err.Error()), sdk.WithErrorCode(404))
	case errors.Is(err, domain.ErrInvalidRequest):
		return sdk.ToTerminalError(fmt.Errorf("[ROLLOUT:INVALID] %s", err.Error()), sdk.WithErrorCode(400))
	case errors.Is(err, domain.ErrAgentOffline):
		return sdk.ToTerminalError(fmt.Errorf("[ROLLOUT:AGENT_OFFLINE] %s", err.Error()), sdk.WithErrorCode(409))
	case errors.Is(err, domain.ErrIncompatibleRuntime):
		return sdk.ToTerminalError(fmt.Errorf("[ROLLOUT:INCOMPATIBLE] %s", err.Error()), sdk.WithErrorCode(412))
	case errors.Is(err, domain.ErrNoPreviousRevision):
		return sdk.ToTerminalError(fmt.Errorf("[ROLLOUT:NO_PREVIOUS] %s", err.Error()), sdk.WithErrorCode(409))
	case errors.Is(err, domain.ErrOwnedByManual):
		return sdk.ToTerminalError(fmt.Errorf("[ROLLOUT:OWNED_MANUAL] %s", err.Error()), sdk.WithErrorCode(409))
	case errors.Is(err, domain.ErrDeliveryFailed):
		return sdk.ToTerminalError(fmt.Errorf("[ROLLOUT:DELIVERY_FAILED] %s", err.Error()), sdk.WithErrorCode(503))
	default:
		// Leave storage unavailability non-terminal so Restate can retry safely.
		return errors.New("rollout execution unavailable")
	}
}
