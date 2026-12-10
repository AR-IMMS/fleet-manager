package restateclient

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
	restate "github.com/restatedev/sdk-go"
	"github.com/restatedev/sdk-go/ingress"
)

// RestateDeploymentDispatcher submits BulkDeploymentWorkflow runs to Restate Ingress.
type RestateDeploymentDispatcher struct {
	client *ingress.Client
}

// NewRestateDeploymentDispatcher builds an async Restate Workflow dispatcher for bulk rollouts.
func NewRestateDeploymentDispatcher(ingressURL, authKey string) (*RestateDeploymentDispatcher, error) {
	if strings.TrimSpace(ingressURL) == "" {
		return nil, errors.New("restate ingress URL is required")
	}
	var opts []ingress.ClientOption
	if strings.TrimSpace(authKey) != "" {
		opts = append(opts, ingress.WithAuthKey(strings.TrimSpace(authKey)))
	}
	return &RestateDeploymentDispatcher{
		client: ingress.NewClient(strings.TrimRight(ingressURL, "/"), opts...),
	}, nil
}

// StartDeployment asynchronously triggers BulkDeploymentWorkflow.Run for DeploymentID.
func (d *RestateDeploymentDispatcher) StartDeployment(ctx context.Context, cmd port.RunDeploymentCommand) error {
	if !domain.IsValidUUID(cmd.DeploymentID) {
		return fmt.Errorf("%w: deployment_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	wf := ingress.Workflow[port.RunDeploymentCommand, struct {
		DeploymentID string `json:"deployment_id"`
	}](d.client, "BulkDeploymentWorkflow", cmd.DeploymentID, "Run")
	_, err := wf.Send(ctx, cmd, restate.WithIdempotencyKey("run-"+cmd.DeploymentID))
	return err
}

// DirectDeploymentDispatcher runs bounded concurrent bulk fan-out in-process when Restate is disabled.
type DirectDeploymentDispatcher struct {
	reconciler port.ReconcilerDispatcher
	store      port.DeploymentStore
	wg         sync.WaitGroup
}

// NewDirectDeploymentDispatcher constructs an in-process bounded fan-out DeploymentDispatcher.
func NewDirectDeploymentDispatcher(reconciler port.ReconcilerDispatcher, store port.DeploymentStore) (*DirectDeploymentDispatcher, error) {
	if reconciler == nil || store == nil {
		return nil, errors.New("direct deployment dispatcher requires reconciler and deployment store")
	}
	return &DirectDeploymentDispatcher{
		reconciler: reconciler,
		store:      store,
	}, nil
}

// StartDeployment launches bounded concurrent AgentReconciler.Assign calls for all targets.
func (d *DirectDeploymentDispatcher) StartDeployment(_ context.Context, cmd port.RunDeploymentCommand) error {
	maxConc := cmd.MaxConcurrency
	if maxConc <= 0 {
		maxConc = domain.DefaultBulkFanOutConcurrency
	}
	targets := append([]string(nil), cmd.TargetAgentIDs...)
	depUC := usecase.DeploymentUseCase{Deployments: d.store}

	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		sem := make(chan struct{}, maxConc)
		var inner sync.WaitGroup
		for _, agentID := range targets {
			sem <- struct{}{}
			inner.Add(1)
			go func(id string) {
				defer inner.Done()
				defer func() { <-sem }()
				runCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				assignment, err := d.reconciler.Assign(runCtx, port.AssignCommand{
					AgentID:        id,
					RevisionID:     cmd.RevisionID,
					ManagedBy:      domain.ManagedByDeployment,
					OwnerID:        cmd.DeploymentID,
					ActorID:        cmd.ActorID,
					ForceOverride:  cmd.ForceOverride,
					DeferIfOffline: true,
					IdempotencyKey: fmt.Sprintf("dep-%s-%s", cmd.DeploymentID, id),
				})
				_, _ = depUC.RecordTargetAssignOutcome(runCtx, cmd.DeploymentID, id, assignment, err)
			}(agentID)
		}
		inner.Wait()
	}()
	return nil
}

// Stop waits for any in-flight direct fan-out batches to finish before shutdown.
func (d *DirectDeploymentDispatcher) Stop(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.wg.Wait()
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
