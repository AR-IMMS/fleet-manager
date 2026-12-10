package restate

import (
	"context"
	"errors"
	"testing"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
	sdk "github.com/restatedev/sdk-go"
)

type stubDeployStore struct{}

func (stubDeployStore) CreateOrGetByIdempotencyKey(_ context.Context, dep domain.Deployment) (domain.Deployment, bool, error) {
	return dep, false, nil
}
func (stubDeployStore) GetByID(context.Context, string) (domain.Deployment, error) {
	return domain.Deployment{}, domain.ErrDeploymentNotFound
}
func (stubDeployStore) List(context.Context, port.DeploymentListQuery) (port.DeploymentPage, error) {
	return port.DeploymentPage{}, nil
}
func (stubDeployStore) UpdateTarget(context.Context, string, string, port.DeploymentTargetUpdate) (domain.Deployment, bool, error) {
	return domain.Deployment{}, false, nil
}
func (stubDeployStore) FindPendingOfflineByAgentID(context.Context, string) ([]domain.Deployment, error) {
	return nil, nil
}

func TestBulkDeploymentWorkflowDefinitionAndErrorDecode(t *testing.T) {
	if _, err := NewBulkDeploymentWorkflow(usecase.DeploymentUseCase{}); err == nil {
		t.Fatal("expected error for missing DeploymentStore")
	}

	wf, err := NewBulkDeploymentWorkflow(usecase.DeploymentUseCase{
		Deployments: stubDeployStore{},
	})
	if err != nil {
		t.Fatalf("NewBulkDeploymentWorkflow failed: %v", err)
	}
	def := wf.Definition()
	if def.Name() != WorkflowName || len(def.Handlers()) != 2 {
		t.Fatalf("unexpected workflow definition: name=%q handlers=%d", def.Name(), len(def.Handlers()))
	}

	if got := decodeRolloutCallError(sdk.ToTerminalError(errors.New("[ROLLOUT:OWNED_MANUAL] owned"), sdk.WithErrorCode(409))); !errors.Is(got, domain.ErrOwnedByManual) {
		t.Fatalf("expected ErrOwnedByManual, got %v", got)
	}
	if got := decodeRolloutCallError(sdk.ToTerminalError(errors.New("[ROLLOUT:AGENT_OFFLINE] offline"), sdk.WithErrorCode(409))); !errors.Is(got, domain.ErrAgentOffline) {
		t.Fatalf("expected ErrAgentOffline, got %v", got)
	}
}
