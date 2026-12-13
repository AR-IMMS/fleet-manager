package nats

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
	platformnats "github.com/AR-IMMS/fleet-manager/internal/platform/nats"
	"github.com/google/uuid"
)

type stubReconciler struct {
	mu       sync.Mutex
	assigned []port.AssignCommand
	errByID  map[string]error
}

func (s *stubReconciler) Assign(_ context.Context, cmd port.AssignCommand) (domain.Assignment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.assigned = append(s.assigned, cmd)
	if err := s.errByID[cmd.AgentID]; err != nil {
		return domain.Assignment{}, err
	}
	return domain.Assignment{
		AgentID:           cmd.AgentID,
		DesiredRevisionID: cmd.RevisionID,
		ManagedBy:         domain.ManagedByManual,
		OwnerID:           cmd.OwnerID,
	}, nil
}

func (s *stubReconciler) Rollback(context.Context, port.RollbackCommand) (domain.Assignment, error) {
	return domain.Assignment{}, nil
}
func (s *stubReconciler) ReleaseManual(context.Context, port.ReleaseManualCommand) (domain.Assignment, error) {
	return domain.Assignment{}, nil
}
func (s *stubReconciler) GetAssignment(context.Context, string) (domain.Assignment, error) {
	return domain.Assignment{}, nil
}
func (s *stubReconciler) NotifyStatus(context.Context, port.StatusNotification) error { return nil }
func (s *stubReconciler) NotifyAgentConnected(context.Context, port.AgentConnectedNotification) error {
	return nil
}

type memDeploymentStore struct {
	mu          sync.Mutex
	deployments map[string]domain.Deployment
}

func (m *memDeploymentStore) CreateOrGetByIdempotencyKey(_ context.Context, dep domain.Deployment) (domain.Deployment, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deployments[dep.DeploymentID] = dep
	return dep, false, nil
}
func (m *memDeploymentStore) GetByID(_ context.Context, id string) (domain.Deployment, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	dep, ok := m.deployments[id]
	if !ok {
		return domain.Deployment{}, domain.ErrDeploymentNotFound
	}
	return dep, nil
}
func (m *memDeploymentStore) List(context.Context, port.DeploymentListQuery) (port.DeploymentPage, error) {
	return port.DeploymentPage{}, nil
}
func (m *memDeploymentStore) UpdateTarget(_ context.Context, deploymentID, agentID string, update port.DeploymentTargetUpdate) (domain.Deployment, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	dep := m.deployments[deploymentID]
	updated := false
	for i, tgt := range dep.Targets {
		if tgt.AgentID == agentID {
			if update.OnlyIfCurrentState == "" || tgt.State == update.OnlyIfCurrentState {
				dep.Targets[i].State = update.State
				dep.Targets[i].SkipReason = update.SkipReason
				dep.Targets[i].ManagedBy = update.ManagedBy
				dep.Targets[i].PreviousRevisionID = update.PreviousRevisionID
				dep.Targets[i].LastError = update.LastError
				updated = true
			}
		}
	}
	dep.UpdatedAt = update.UpdatedAt
	m.deployments[deploymentID] = dep
	return dep, updated, nil
}

func TestDeploymentDispatcherAndWorkerPool_LiveNATS(t *testing.T) {
	url := os.Getenv("FLEET_NATS_URL")
	if url == "" {
		t.Skip("set FLEET_NATS_URL to run live NATS DeploymentWorkerPool test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	client, err := platformnats.Connect(ctx, platformnats.Options{URL: url, Name: "rollout-worker-test"})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer func() { _ = client.Close(context.Background()) }()

	depID := uuid.NewString()
	revID := uuid.NewString()
	agentA := uuid.NewString()
	agentB := uuid.NewString()

	dep, err := domain.NewDeployment(
		depID,
		"idem-"+depID,
		domain.RevisionTarget{RevisionID: revID, SHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
		[]string{agentA, agentB},
		false,
		"admin-1",
		time.Now().UTC(),
	)
	if err != nil {
		t.Fatalf("NewDeployment: %v", err)
	}
	store := &memDeploymentStore{deployments: map[string]domain.Deployment{depID: dep}}
	rec := &stubReconciler{errByID: map[string]error{agentB: domain.ErrOwnedByManual}}

	pool, err := NewDeploymentWorkerPool(client.JetStream(), rec, store, 4, nil)
	if err != nil {
		t.Fatalf("NewDeploymentWorkerPool: %v", err)
	}
	if err := pool.Start(ctx); err != nil {
		t.Fatalf("Start pool: %v", err)
	}
	defer func() { _ = pool.Stop(context.Background()) }()

	disp, err := NewDeploymentDispatcher(client.JetStream())
	if err != nil {
		t.Fatalf("NewDeploymentDispatcher: %v", err)
	}
	if err := disp.StartDeployment(ctx, port.RunDeploymentCommand{
		DeploymentID:   depID,
		RevisionID:     revID,
		TargetAgentIDs: []string{agentA, agentB},
		ActorID:        "admin-1",
	}); err != nil {
		t.Fatalf("StartDeployment: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		got, _ := store.GetByID(ctx, depID)
		done := true
		for _, tgt := range got.Targets {
			if tgt.State == domain.TargetStateQueued {
				done = false
				break
			}
		}
		if done {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	finalDep, _ := store.GetByID(ctx, depID)
	states := map[string]domain.TargetState{}
	for _, tgt := range finalDep.Targets {
		states[tgt.AgentID] = tgt.State
	}
	if states[agentA] != domain.TargetStateDispatched || states[agentB] != domain.TargetStateSkipped {
		t.Fatalf("expected agentA=DISPATCHED, agentB=SKIPPED, got %+v", states)
	}
}
