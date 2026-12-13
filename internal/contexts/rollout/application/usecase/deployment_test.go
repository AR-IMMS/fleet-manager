package usecase

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
	"github.com/AR-IMMS/fleet-manager/internal/shared/brancherr"
)

type memDeploymentStore struct {
	mu     sync.Mutex
	byID   map[string]domain.Deployment
	byIdem map[string]string
}

func newMemDeploymentStore() *memDeploymentStore {
	return &memDeploymentStore{
		byID:   map[string]domain.Deployment{},
		byIdem: map[string]string{},
	}
}

func (s *memDeploymentStore) CreateOrGetByIdempotencyKey(_ context.Context, dep domain.Deployment) (domain.Deployment, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if existingID, ok := s.byIdem[dep.IdempotencyKey]; ok {
		existing := s.byID[existingID]
		if existing.RequestHash != dep.RequestHash {
			return domain.Deployment{}, false, domain.ErrIdempotencyConflict
		}
		return existing.Clone(), true, nil
	}
	stored := dep.Clone()
	s.byID[stored.DeploymentID] = stored
	s.byIdem[stored.IdempotencyKey] = stored.DeploymentID
	return stored.Clone(), false, nil
}

func (s *memDeploymentStore) GetByID(_ context.Context, deploymentID string) (domain.Deployment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	dep, ok := s.byID[deploymentID]
	if !ok {
		return domain.Deployment{}, domain.ErrDeploymentNotFound
	}
	return dep.Clone(), nil
}

func (s *memDeploymentStore) List(_ context.Context, query port.DeploymentListQuery) (port.DeploymentPage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var items []domain.Deployment
	for _, d := range s.byID {
		if query.Status != "" && d.Status != query.Status {
			continue
		}
		items = append(items, d.Clone())
	}
	slices.SortFunc(items, func(a, b domain.Deployment) int {
		if !a.CreatedAt.Equal(b.CreatedAt) {
			if a.CreatedAt.After(b.CreatedAt) {
				return -1
			}
			return 1
		}
		return strings.Compare(b.DeploymentID, a.DeploymentID)
	})
	if len(items) > query.Limit && query.Limit > 0 {
		items = items[:query.Limit]
	}
	return port.DeploymentPage{Items: items}, nil
}

func (s *memDeploymentStore) UpdateTarget(_ context.Context, deploymentID, agentID string, update port.DeploymentTargetUpdate) (domain.Deployment, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	dep, ok := s.byID[deploymentID]
	if !ok {
		return domain.Deployment{}, false, domain.ErrDeploymentNotFound
	}
	updated := false
	for i := range dep.Targets {
		if dep.Targets[i].AgentID != agentID {
			continue
		}
		if update.OnlyIfCurrentState != "" && dep.Targets[i].State != update.OnlyIfCurrentState {
			return dep.Clone(), false, nil
		}
		dep.Targets[i].State = update.State
		if update.ManagedBy != "" {
			dep.Targets[i].ManagedBy = update.ManagedBy
		}
		dep.Targets[i].SkipReason = update.SkipReason
		if update.PreviousRevisionID != "" {
			dep.Targets[i].PreviousRevisionID = update.PreviousRevisionID
		}
		dep.Targets[i].LastError = update.LastError
		dep.Targets[i].UpdatedAt = update.UpdatedAt.UTC()
		updated = true
		break
	}
	if !updated {
		return domain.Deployment{}, false, domain.ErrDeploymentTargetNotFound
	}
	dep.Summary, dep.Status = domain.ComputeDeploymentSummary(dep.Targets)
	dep.UpdatedAt = update.UpdatedAt.UTC()
	s.byID[deploymentID] = dep
	return dep.Clone(), true, nil
}

type spyDeploymentRunner struct {
	mu      sync.Mutex
	started []port.RunDeploymentCommand
}

func (r *spyDeploymentRunner) StartDeployment(_ context.Context, cmd port.RunDeploymentCommand) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.started = append(r.started, cmd)
	return nil
}

type stubReconcilerDispatcher struct {
	assignFn   func(context.Context, port.AssignCommand) (domain.Assignment, error)
	rollbackFn func(context.Context, port.RollbackCommand) (domain.Assignment, error)
	getFn      func(context.Context, string) (domain.Assignment, error)
}

func (s stubReconcilerDispatcher) Assign(ctx context.Context, cmd port.AssignCommand) (domain.Assignment, error) {
	return s.assignFn(ctx, cmd)
}

func (s stubReconcilerDispatcher) Rollback(ctx context.Context, cmd port.RollbackCommand) (domain.Assignment, error) {
	return s.rollbackFn(ctx, cmd)
}

func (s stubReconcilerDispatcher) ReleaseManual(context.Context, port.ReleaseManualCommand) (domain.Assignment, error) {
	return domain.Assignment{}, nil
}

func (s stubReconcilerDispatcher) GetAssignment(ctx context.Context, agentID string) (domain.Assignment, error) {
	return s.getFn(ctx, agentID)
}

func (s stubReconcilerDispatcher) NotifyStatus(context.Context, port.StatusNotification) error {
	return nil
}

func (s stubReconcilerDispatcher) NotifyAgentConnected(context.Context, port.AgentConnectedNotification) error {
	return nil
}

func TestDeploymentUseCaseCreateIdempotencyBranchGuardsAndRollbackOwnershipCheck(t *testing.T) {
	h1 := strings.Repeat("1", 64)
	agentA := "11111111-1111-4111-8111-111111111111"
	agentB := "22222222-2222-4222-8222-222222222222"
	depStore := newMemDeploymentStore()
	runner := &spyDeploymentRunner{}
	revs := fakeRevisions{items: map[string]port.RevisionSnapshot{
		ucRev1ID: {RevisionID: ucRev1ID, SHA256: h1, RawYAML: "receivers:\n  nop:\n"},
		ucRev2ID: {RevisionID: ucRev2ID, SHA256: strings.Repeat("2", 64), RawYAML: "receivers:\n  nop:\n"},
	}}
	activeByAgent := map[string]domain.Assignment{}
	var rollbackCalls int

	uc := DeploymentUseCase{
		Revisions:   revs,
		Deployments: depStore,
		Runner:      runner,
		Reconciler: stubReconcilerDispatcher{
			getFn: func(_ context.Context, agentID string) (domain.Assignment, error) {
				a, ok := activeByAgent[agentID]
				if !ok {
					return domain.Assignment{}, domain.ErrAssignmentNotFound
				}
				return a, nil
			},
			rollbackFn: func(_ context.Context, cmd port.RollbackCommand) (domain.Assignment, error) {
				rollbackCalls++
				return domain.Assignment{
					AgentID:           cmd.AgentID,
					DesiredRevisionID: cmd.TargetRevisionID,
					ManagedBy:         domain.ManagedByManual,
					State:             domain.AssignmentStatePending,
				}, nil
			},
		},
	}

	// Deferred branch guards
	var be *brancherr.BranchError
	if _, err := uc.Create(context.Background(), CreateDeploymentRequest{CanaryPercent: 10}); !errors.As(err, &be) || be.Tag != "BRANCH[G04-P01-CanaryAndRingRollout]" {
		t.Fatalf("expected Canary branch error, got %v", err)
	}
	if _, err := uc.Create(context.Background(), CreateDeploymentRequest{TargetQuery: "env=prod"}); !errors.As(err, &be) || be.Tag != "BRANCH[G04-P01-DynamicQueryTargetResolution]" {
		t.Fatalf("expected DynamicQuery branch error, got %v", err)
	}
	ts := time.Now().Add(time.Hour)
	if _, err := uc.Create(context.Background(), CreateDeploymentRequest{ScheduledAt: &ts}); !errors.As(err, &be) || be.Tag != "BRANCH[G04-P02-MaintenanceWindowScheduling]" {
		t.Fatalf("expected MaintenanceWindow branch error, got %v", err)
	}

	// Create deployment starts fan-out once and deduplicates repeat calls with same payload.
	res1, err := uc.Create(context.Background(), CreateDeploymentRequest{
		RevisionID:     ucRev2ID,
		TargetAgentIDs: []string{agentA, agentB},
		ActorID:        "ops-1",
		IdempotencyKey: "deploy-key-1",
	})
	if err != nil || res1.Deduplicated || len(runner.started) != 1 || runner.started[0].MaxConcurrency != domain.DefaultBulkFanOutConcurrency {
		t.Fatalf("unexpected Create #1: res=%+v started=%+v err=%v", res1, runner.started, err)
	}
	res2, err := uc.Create(context.Background(), CreateDeploymentRequest{
		RevisionID:     ucRev2ID,
		TargetAgentIDs: []string{agentB, agentA},
		ActorID:        "ops-1",
		IdempotencyKey: "deploy-key-1",
	})
	if err != nil || !res2.Deduplicated || res2.Deployment.DeploymentID != res1.Deployment.DeploymentID || len(runner.started) != 1 {
		t.Fatalf("expected idempotent dedupe without re-triggering runner, res2=%+v started=%d err=%v", res2, len(runner.started), err)
	}

	// Different payload on same IdempotencyKey -> ErrIdempotencyConflict.
	if _, err := uc.Create(context.Background(), CreateDeploymentRequest{
		RevisionID:     ucRev1ID,
		TargetAgentIDs: []string{agentA},
		ActorID:        "ops-1",
		IdempotencyKey: "deploy-key-1",
	}); !errors.Is(err, domain.ErrIdempotencyConflict) {
		t.Fatalf("expected ErrIdempotencyConflict, got %v", err)
	}

	// AtomicAll rollback guard -> BRANCH[G04-P02-DistributedAtomicRollback].
	if _, err := uc.RollbackTarget(context.Background(), RollbackDeploymentTargetRequest{
		DeploymentID:   res1.Deployment.DeploymentID,
		AgentID:        agentA,
		ActorID:        "ops-1",
		IdempotencyKey: "rb-0",
		AtomicAll:      true,
	}); !errors.As(err, &be) || be.Tag != "BRANCH[G04-P02-DistributedAtomicRollback]" {
		t.Fatalf("expected DistributedAtomicRollback branch error, got %v", err)
	}

	// Target outcome recording.
	_, err = uc.RecordTargetAssignOutcome(context.Background(), res1.Deployment.DeploymentID, agentA, domain.Assignment{
		AgentID:            agentA,
		ManagedBy:          domain.ManagedByManual,
		OwnerID:            res1.Deployment.DeploymentID,
		PreviousRevisionID: ucRev1ID,
		State:              domain.AssignmentStatePending,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Ownership guard on RollbackTarget: reject when active owner changed to MANUAL or another Deployment.
	activeByAgent[agentA] = domain.Assignment{
		AgentID:           agentA,
		ManagedBy:         domain.ManagedByManual,
		OwnerID:           "admin-override",
		DesiredRevisionID: ucRev2ID,
	}
	if _, err := uc.RollbackTarget(context.Background(), RollbackDeploymentTargetRequest{
		DeploymentID:   res1.Deployment.DeploymentID,
		AgentID:        agentA,
		ActorID:        "ops-1",
		IdempotencyKey: "rb-1",
	}); !errors.Is(err, domain.ErrDeploymentOwnershipChanged) {
		t.Fatalf("expected ErrDeploymentOwnershipChanged for MANUAL takeover, got %v", err)
	}

	activeByAgent[agentA] = domain.Assignment{
		AgentID:           agentA,
		ManagedBy:         domain.ManagedByManual,
		OwnerID:           "99999999-9999-4999-8999-999999999999",
		DesiredRevisionID: ucRev2ID,
	}
	if _, err := uc.RollbackTarget(context.Background(), RollbackDeploymentTargetRequest{
		DeploymentID:   res1.Deployment.DeploymentID,
		AgentID:        agentA,
		ActorID:        "ops-1",
		IdempotencyKey: "rb-2",
	}); !errors.Is(err, domain.ErrDeploymentOwnershipChanged) {
		t.Fatalf("expected ErrDeploymentOwnershipChanged for newer deployment, got %v", err)
	}

	// When active assignment belongs to this deployment, rollback succeeds using recorded PreviousRevisionID.
	activeByAgent[agentA] = domain.Assignment{
		AgentID:            agentA,
		ManagedBy:          domain.ManagedByManual,
		OwnerID:            res1.Deployment.DeploymentID,
		DesiredRevisionID:  ucRev2ID,
		PreviousRevisionID: ucRev1ID,
	}
	rbRes, err := uc.RollbackTarget(context.Background(), RollbackDeploymentTargetRequest{
		DeploymentID:   res1.Deployment.DeploymentID,
		AgentID:        agentA,
		ActorID:        "ops-1",
		IdempotencyKey: "rb-3",
	})
	if err != nil || rollbackCalls != 1 || rbRes.Assignment.DesiredRevisionID != ucRev1ID {
		t.Fatalf("expected RollbackTarget success to rev1, got %+v calls=%d err=%v", rbRes, rollbackCalls, err)
	}
}

func TestDeploymentUseCaseDynamicAssignmentJoinAndSkippedOutcomes(t *testing.T) {
	h1 := strings.Repeat("1", 64)
	agentA := "11111111-1111-4111-8111-111111111111"
	agentB := "22222222-2222-4222-8222-222222222222"
	agentC := "33333333-3333-4333-8333-333333333333"
	depStore := newMemDeploymentStore()
	assignStore := newFakeStore()
	revs := fakeRevisions{items: map[string]port.RevisionSnapshot{
		ucRev1ID: {RevisionID: ucRev1ID, SHA256: h1, RawYAML: "receivers:\n  nop:\n"},
	}}
	uc := DeploymentUseCase{
		Revisions:   revs,
		Deployments: depStore,
		Assignments: assignStore,
		Runner:      &spyDeploymentRunner{},
	}

	res, err := uc.Create(context.Background(), CreateDeploymentRequest{
		RevisionID:     ucRev1ID,
		TargetAgentIDs: []string{agentA, agentB, agentC},
		ActorID:        "ops-1",
		IdempotencyKey: "deploy-join-key-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	depID := res.Deployment.DeploymentID

	// agentA -> DISPATCHED, agentB -> SKIPPED (OWNED_BY_MANUAL), agentC -> SKIPPED (AGENT_NOT_FOUND_OR_REVOKED).
	_, _ = uc.RecordTargetAssignOutcome(context.Background(), depID, agentA, domain.Assignment{
		AgentID: agentA, ManagedBy: domain.ManagedByManual, OwnerID: depID, DesiredHash: h1, State: domain.AssignmentStatePending,
	}, nil)
	_, _ = uc.RecordTargetAssignOutcome(context.Background(), depID, agentB, domain.Assignment{}, domain.ErrOwnedByManual)
	_, _ = uc.RecordTargetAssignOutcome(context.Background(), depID, agentC, domain.Assignment{}, domain.ErrAgentOffline)

	// Persist CONVERGED assignment for agentA -> Get & List should join live state -> COMPLETED!
	_ = assignStore.Upsert(context.Background(), domain.Assignment{
		AgentID:         agentA,
		EnrollmentID:    "enroll-a",
		ManagedBy:       domain.ManagedByManual,
		OwnerID:         depID,
		DesiredHash:     h1,
		ReportedHash:    h1,
		ReportedStatus:  "APPLIED",
		ReportedHealthy: true,
	})

	got, err := uc.Get(context.Background(), depID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != domain.DeploymentStatusCompleted || got.Summary.Dispatched != 1 || got.Summary.Converged != 1 || got.Summary.Skipped != 2 {
		t.Fatalf("expected dynamic join COMPLETED with 1 converged + 2 skipped, got status=%s summary=%+v", got.Status, got.Summary)
	}
	if got.Targets[0].State != domain.TargetStateDispatched || got.Targets[0].AssignmentState != domain.AssignmentStateConverged {
		t.Fatalf("expected target 0 DISPATCHED+CONVERGED, got %+v", got.Targets[0])
	}
	if got.Targets[1].SkipReason != domain.SkipReasonOwnedByManual || got.Targets[2].SkipReason != domain.SkipReasonAgentNotFoundOrRevoked {
		t.Fatalf("unexpected skip reasons: %+v", got.Targets)
	}

	page, err := uc.List(context.Background(), port.DeploymentListQuery{Status: domain.DeploymentStatusCompleted})
	if err != nil || len(page.Items) != 1 || page.Items[0].Summary.Converged != 1 {
		t.Fatalf("expected filtered List returning 1 COMPLETED deployment, got %+v err=%v", page, err)
	}
}
