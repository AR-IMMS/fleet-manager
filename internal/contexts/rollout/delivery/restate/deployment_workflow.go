package restate

import (
	"fmt"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
	sdk "github.com/restatedev/sdk-go"
)

const (
	WorkflowName     = "BulkDeploymentWorkflow"
	progressStateKey = "progress"
)

// DeploymentProgress mirrors bounded fan-out progress inside durable Restate workflow state.
type DeploymentProgress struct {
	DeploymentID     string            `json:"deployment_id"`
	Total            int               `json:"total"`
	Processed        int               `json:"processed"`
	CompletedTargets map[string]string `json:"completed_targets"`
	UpdatedAt        time.Time         `json:"updated_at"`
}

// BulkDeploymentWorkflow orchestrates bounded-concurrency fan-out across AgentReconciler Virtual Objects.
type BulkDeploymentWorkflow struct {
	uc usecase.DeploymentUseCase
}

// NewBulkDeploymentWorkflow constructs a Restate Workflow for G04 bulk rollouts.
func NewBulkDeploymentWorkflow(uc usecase.DeploymentUseCase) (*BulkDeploymentWorkflow, error) {
	if uc.Deployments == nil {
		return nil, fmt.Errorf("BulkDeploymentWorkflow deployment store is required")
	}
	return &BulkDeploymentWorkflow{uc: uc}, nil
}

// Definition registers BulkDeploymentWorkflow as a Restate Workflow.
func (w *BulkDeploymentWorkflow) Definition() sdk.ServiceDefinition {
	return sdk.NewWorkflow(WorkflowName).
		Handler("Run", sdk.NewWorkflowHandler(w.Run)).
		Handler("GetProgress", sdk.NewWorkflowSharedHandler(w.GetProgress))
}

// Run fans out AgentReconciler.Assign with sliding-window concurrency <= maxConcurrency
// using sdk.WaitFirst and durable sdk.Run/sdk.Set checkpoints.
func (w *BulkDeploymentWorkflow) Run(ctx sdk.WorkflowContext, cmd port.RunDeploymentCommand) (DeploymentProgress, error) {
	deploymentID := sdk.Key(ctx)
	if deploymentID == "" {
		deploymentID = cmd.DeploymentID
	}
	maxConc := cmd.MaxConcurrency
	if maxConc <= 0 {
		maxConc = domain.DefaultBulkFanOutConcurrency
	}
	if maxConc > len(cmd.TargetAgentIDs) && len(cmd.TargetAgentIDs) > 0 {
		maxConc = len(cmd.TargetAgentIDs)
	}

	progress := DeploymentProgress{
		DeploymentID:     deploymentID,
		Total:            len(cmd.TargetAgentIDs),
		CompletedTargets: make(map[string]string, len(cmd.TargetAgentIDs)),
	}
	sdk.Set(ctx, progressStateKey, progress)

	nextIdx := 0
	active := make([]sdk.Future, 0, maxConc)
	futToAgent := make(map[sdk.Future]string, maxConc)

	enqueueNext := func() {
		agentID := cmd.TargetAgentIDs[nextIdx]
		nextIdx++
		fut := sdk.Object[domain.Assignment](ctx, ObjectName, agentID, "Assign").RequestFuture(port.AssignCommand{
			AgentID:        agentID,
			RevisionID:     cmd.RevisionID,
			ManagedBy:      domain.ManagedByDeployment,
			OwnerID:        deploymentID,
			ActorID:        cmd.ActorID,
			ForceOverride:  cmd.ForceOverride,
			DeferIfOffline: true,
			IdempotencyKey: fmt.Sprintf("dep-%s-%s", deploymentID, agentID),
		})
		active = append(active, fut)
		futToAgent[fut] = agentID
	}

	for nextIdx < len(cmd.TargetAgentIDs) || len(active) > 0 {
		for len(active) < maxConc && nextIdx < len(cmd.TargetAgentIDs) {
			enqueueNext()
		}
		if len(active) == 0 {
			break
		}
		completed, waitErr := sdk.WaitFirst(ctx, active...)
		if waitErr != nil {
			return DeploymentProgress{}, waitErr
		}
		agentID := futToAgent[completed]
		delete(futToAgent, completed)
		active = removeFuture(active, completed)

		assignment, callErr := completed.(sdk.ResponseFuture[domain.Assignment]).Response()
		mappedErr := decodeRolloutCallError(callErr)

		target, runErr := sdk.Run(ctx, func(runCtx sdk.RunContext) (domain.DeploymentTarget, error) {
			res, recErr := w.uc.RecordTargetAssignOutcome(runCtx, deploymentID, agentID, assignment, mappedErr)
			if recErr != nil {
				return domain.DeploymentTarget{}, mapError(recErr)
			}
			return res, nil
		})
		if runErr != nil {
			return DeploymentProgress{}, runErr
		}
		progress.Processed++
		progress.CompletedTargets[agentID] = string(target.State)
		progress.UpdatedAt = target.UpdatedAt
		sdk.Set(ctx, progressStateKey, progress)
	}

	return progress, nil
}

// GetProgress returns the current durable workflow progress snapshot.
func (w *BulkDeploymentWorkflow) GetProgress(ctx sdk.WorkflowSharedContext, _ struct{}) (DeploymentProgress, error) {
	return sdk.Get[DeploymentProgress](ctx, progressStateKey)
}

func removeFuture(items []sdk.Future, target sdk.Future) []sdk.Future {
	for i, item := range items {
		if item == target {
			return append(items[:i], items[i+1:]...)
		}
	}
	return items
}

func decodeRolloutCallError(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "[ROLLOUT:NON_LINUX]"):
		return domain.ErrNonLinuxRemoteConfig("")
	case strings.Contains(msg, "[ROLLOUT:ASSIGNMENT_NOT_FOUND]"):
		return domain.ErrAssignmentNotFound
	case strings.Contains(msg, "[ROLLOUT:REVISION_NOT_FOUND]"):
		return domain.ErrRevisionNotFound
	case strings.Contains(msg, "[ROLLOUT:INVALID]"):
		return fmt.Errorf("%w: %s", domain.ErrInvalidRequest, msg)
	case strings.Contains(msg, "[ROLLOUT:AGENT_OFFLINE]"):
		return domain.ErrAgentOffline
	case strings.Contains(msg, "[ROLLOUT:INCOMPATIBLE]"):
		return fmt.Errorf("%w: %s", domain.ErrIncompatibleRuntime, msg)
	case strings.Contains(msg, "[ROLLOUT:NO_PREVIOUS]"):
		return domain.ErrNoPreviousRevision
	case strings.Contains(msg, "[ROLLOUT:OWNED_MANUAL]"):
		return domain.ErrOwnedByManual
	case strings.Contains(msg, "[ROLLOUT:DELIVERY_FAILED]"):
		return domain.ErrDeliveryFailed
	default:
		return err
	}
}
