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
	prevStatus := dep.Status
	dep.Summary, dep.Status = domain.ComputeDeploymentSummary(dep.Targets)
	if prevStatus == domain.DeploymentStatusScheduled || prevStatus == domain.DeploymentStatusPaused || prevStatus == domain.DeploymentStatusRolledBack || prevStatus == domain.DeploymentStatusCancelled {
		dep.Status = prevStatus
	}
	dep.UpdatedAt = update.UpdatedAt.UTC()
	s.byID[deploymentID] = dep
	return dep.Clone(), true, nil
}

func (s *memDeploymentStore) ListActiveStaged(_ context.Context) ([]domain.Deployment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []domain.Deployment
	for _, d := range s.byID {
		if d.Status == domain.DeploymentStatusScheduled || (d.Status == domain.DeploymentStatusInProgress && (d.TotalWaves > 1 || d.AutoRollback)) {
			out = append(out, d.Clone())
		}
	}
	return out, nil
}

func (s *memDeploymentStore) UpdateDeploymentProgress(_ context.Context, deploymentID string, status domain.DeploymentStatus, currentWave int, pausedReason string, updatedAt time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	dep, ok := s.byID[deploymentID]
	if !ok {
		return domain.ErrDeploymentNotFound
	}
	dep.Status = status
	dep.CurrentWave = currentWave
	dep.PausedReason = pausedReason
	dep.UpdatedAt = updatedAt.UTC()
	s.byID[deploymentID] = dep
	return nil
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

	// Deferred branch guard (TargetQuery remains deferred)
	var be *brancherr.BranchError
	if _, err := uc.Create(context.Background(), CreateDeploymentRequest{TargetQuery: "env=prod"}); !errors.As(err, &be) || be.Tag != "BRANCH[G04-P01-DynamicQueryTargetResolution]" {
		t.Fatalf("expected DynamicQuery branch error, got %v", err)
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
	convergedAt := time.Date(2099, 12, 29, 10, 0, 0, 0, time.UTC)
	_ = assignStore.Upsert(context.Background(), domain.Assignment{
		AgentID:         agentA,
		EnrollmentID:    "enroll-a",
		ManagedBy:       domain.ManagedByManual,
		OwnerID:         depID,
		DesiredHash:     h1,
		ReportedHash:    h1,
		ReportedStatus:  "APPLIED",
		ReportedHealthy: true,
		UpdatedAt:       convergedAt,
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
	if !got.Targets[0].UpdatedAt.Equal(convergedAt) {
		t.Fatalf("expected target UpdatedAt to advance to %s, got %s", convergedAt, got.Targets[0].UpdatedAt)
	}
	if got.Targets[1].SkipReason != domain.SkipReasonOwnedByManual || got.Targets[2].SkipReason != domain.SkipReasonAgentNotFoundOrRevoked {
		t.Fatalf("unexpected skip reasons: %+v", got.Targets)
	}

	page, err := uc.List(context.Background(), port.DeploymentListQuery{Status: domain.DeploymentStatusCompleted})
	if err != nil || len(page.Items) != 1 || page.Items[0].Summary.Converged != 1 {
		t.Fatalf("expected filtered List returning 1 COMPLETED deployment, got %+v err=%v", page, err)
	}
}

func TestDeploymentUseCase_CanaryWaveScheduledAndAutoRollback(t *testing.T) {
	h1 := strings.Repeat("1", 64)
	agent1 := "11111111-1111-4111-8111-111111111111"
	agent2 := "22222222-2222-4222-8222-222222222222"
	agent3 := "33333333-3333-4333-8333-333333333333"
	revs := fakeRevisions{items: map[string]port.RevisionSnapshot{
		ucRev1ID: {RevisionID: ucRev1ID, SHA256: h1, RawYAML: "receivers:\n  nop:\n"},
	}}

	// 1. Scheduled future deployment waits until ScheduledAt passes before dispatching Wave 0.
	var mu sync.Mutex
	curTime := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return curTime
	}
	depStore := newMemDeploymentStore()
	assignStore := newFakeStore()
	runner := &spyDeploymentRunner{}
	var rbCalls int
	uc := DeploymentUseCase{
		Revisions:   revs,
		Deployments: depStore,
		Assignments: assignStore,
		Runner:      runner,
		Reconciler: stubReconcilerDispatcher{
			getFn: func(ctx context.Context, agentID string) (domain.Assignment, error) {
				return assignStore.GetByAgentID(ctx, agentID)
			},
			rollbackFn: func(_ context.Context, cmd port.RollbackCommand) (domain.Assignment, error) {
				rbCalls++
				return domain.Assignment{AgentID: cmd.AgentID, DesiredRevisionID: cmd.TargetRevisionID}, nil
			},
		},
		Now: nowFn,
	}

	schedAt := curTime.Add(30 * time.Minute)
	schedRes, err := uc.Create(context.Background(), CreateDeploymentRequest{
		RevisionID:              ucRev1ID,
		TargetAgentIDs:          []string{agent1, agent2, agent3},
		Strategy:                domain.StrategyCanary,
		CanaryPercent:           34, // ceil(3*0.34)=2 -> wave 0 has 2, wave 1 has 1
		FailureThresholdPercent: 25,
		AutoRollback:            true,
		ScheduledAt:             &schedAt,
		ActorID:                 "ops-1",
		IdempotencyKey:          "canary-sched-1",
	})
	if err != nil {
		t.Fatalf("Create(scheduled canary) error = %v", err)
	}
	if schedRes.Deployment.Status != domain.DeploymentStatusScheduled || schedRes.Deployment.TotalWaves != 2 || len(runner.started) != 0 {
		t.Fatalf("expected SCHEDULED deployment with 2 waves and 0 dispatches, got status=%s waves=%d dispatches=%d",
			schedRes.Deployment.Status, schedRes.Deployment.TotalWaves, len(runner.started))
	}

	// Before scheduledAt -> AdvanceScheduledAndWaves does nothing.
	progressed, err := uc.AdvanceScheduledAndWaves(context.Background())
	if err != nil || progressed != 0 || len(runner.started) != 0 {
		t.Fatalf("expected no progression before scheduledAt, progressed=%d err=%v", progressed, err)
	}

	// Past scheduledAt -> starts Wave 0 (canary subset only).
	mu.Lock()
	curTime = schedAt.Add(time.Second)
	mu.Unlock()
	progressed, err = uc.AdvanceScheduledAndWaves(context.Background())
	if err != nil || progressed != 1 || len(runner.started) != 1 {
		t.Fatalf("expected Wave 0 dispatch after scheduledAt, progressed=%d started=%d err=%v", progressed, len(runner.started), err)
	}
	if len(runner.started[0].TargetAgentIDs) != 2 || runner.started[0].TargetAgentIDs[0] != agent1 || runner.started[0].TargetAgentIDs[1] != agent2 {
		t.Fatalf("expected Wave 0 targets=[agent1 agent2], got %v", runner.started[0].TargetAgentIDs)
	}

	// 2. Converge Wave 0 -> advances to Wave 1.
	_, _ = uc.RecordTargetAssignOutcome(context.Background(), schedRes.Deployment.DeploymentID, agent1, domain.Assignment{
		AgentID: agent1, ManagedBy: domain.ManagedByManual, OwnerID: schedRes.Deployment.DeploymentID, DesiredHash: h1, PreviousRevisionID: ucRev2ID,
	}, nil)
	_, _ = uc.RecordTargetAssignOutcome(context.Background(), schedRes.Deployment.DeploymentID, agent2, domain.Assignment{
		AgentID: agent2, ManagedBy: domain.ManagedByManual, OwnerID: schedRes.Deployment.DeploymentID, DesiredHash: h1, PreviousRevisionID: ucRev2ID,
	}, nil)
	for _, id := range []string{agent1, agent2} {
		_ = assignStore.Upsert(context.Background(), domain.Assignment{
			AgentID: id, EnrollmentID: "e-" + id, ManagedBy: domain.ManagedByManual, OwnerID: schedRes.Deployment.DeploymentID,
			DesiredHash: h1, ReportedHash: h1, ReportedStatus: "APPLIED", ReportedHealthy: true,
		})
	}
	progressed, err = uc.AdvanceScheduledAndWaves(context.Background())
	if err != nil || progressed != 1 || len(runner.started) != 2 || len(runner.started[1].TargetAgentIDs) != 1 || runner.started[1].TargetAgentIDs[0] != agent3 {
		t.Fatalf("expected advance to Wave 1 [agent3], progressed=%d started=%+v err=%v", progressed, runner.started, err)
	}

	// 3. Failure threshold breach on canary triggers auto-rollback -> ROLLED_BACK.
	rbRes, err := uc.Create(context.Background(), CreateDeploymentRequest{
		RevisionID:              ucRev1ID,
		TargetAgentIDs:          []string{agent1, agent2, agent3},
		Strategy:                domain.StrategyCanary,
		CanaryPercent:           34,
		FailureThresholdPercent: 20,
		AutoRollback:            true,
		ActorID:                 "ops-1",
		IdempotencyKey:          "canary-rb-1",
	})
	if err != nil || len(runner.started) != 3 {
		t.Fatalf("Create(auto-rollback canary) failed: err=%v started=%d", err, len(runner.started))
	}
	_, _ = uc.RecordTargetAssignOutcome(context.Background(), rbRes.Deployment.DeploymentID, agent1, domain.Assignment{
		AgentID: agent1, ManagedBy: domain.ManagedByManual, OwnerID: rbRes.Deployment.DeploymentID, DesiredHash: h1, PreviousRevisionID: ucRev2ID,
	}, nil)
	_, _ = uc.RecordTargetAssignOutcome(context.Background(), rbRes.Deployment.DeploymentID, agent2, domain.Assignment{}, domain.ErrIncompatibleRuntime)
	_ = assignStore.Upsert(context.Background(), domain.Assignment{
		AgentID: agent1, EnrollmentID: "e-1", ManagedBy: domain.ManagedByManual, OwnerID: rbRes.Deployment.DeploymentID,
		DesiredHash: h1, ReportedHash: h1, ReportedStatus: "FAILED", ReportedHealthy: false, LastError: "bad pipeline",
	})

	progressed, err = uc.AdvanceScheduledAndWaves(context.Background())
	if err != nil || progressed != 1 {
		t.Fatalf("expected auto-rollback progression, progressed=%d err=%v", progressed, err)
	}
	finalDep, _ := uc.Get(context.Background(), rbRes.Deployment.DeploymentID)
	if finalDep.Status != domain.DeploymentStatusRolledBack || rbCalls != 1 || !strings.Contains(finalDep.PausedReason, "auto-rollback") {
		t.Fatalf("expected ROLLED_BACK with 1 target rolled back, got status=%s reason=%q rbCalls=%d",
			finalDep.Status, finalDep.PausedReason, rbCalls)
	}
}

type stubAgentDir struct {
	byID map[string]port.LiveAgent
}

func (s stubAgentDir) ListAgents() []port.LiveAgent {
	out := make([]port.LiveAgent, 0, len(s.byID))
	for _, a := range s.byID {
		out = append(out, a)
	}
	return out
}

func (s stubAgentDir) GetAgent(agentID string) (port.LiveAgent, bool) {
	a, ok := s.byID[agentID]
	return a, ok
}

func TestDeploymentResumeCancelAndListTargets(t *testing.T) {
	ctx := context.Background()
	h1 := strings.Repeat("1", 64)
	h2 := strings.Repeat("2", 64)
	agent1 := "11111111-1111-4111-8111-111111111111"
	agent2 := "22222222-2222-4222-8222-222222222222"
	agent3 := "33333333-3333-4333-8333-333333333333"

	store := newMemDeploymentStore()
	assignStore := newFakeStore()
	runner := &spyDeploymentRunner{}
	var audits []string
	uc := DeploymentUseCase{
		Revisions: fakeRevisions{items: map[string]port.RevisionSnapshot{
			ucRev1ID: {RevisionID: ucRev1ID, SHA256: h1},
		}},
		Deployments: store,
		Assignments: assignStore,
		Agents: stubAgentDir{byID: map[string]port.LiveAgent{
			agent1: {AgentID: agent1, Hostname: "web-prod-01"},
			agent2: {AgentID: agent2, Hostname: "web-prod-02"},
			agent3: {AgentID: agent3, Hostname: "web-prod-03"},
		}},
		Runner: runner,
		Audit: func(_ context.Context, action, _, _ string, _ map[string]string) {
			audits = append(audits, action)
		},
	}

	created, err := uc.Create(ctx, CreateDeploymentRequest{
		RevisionID:     ucRev1ID,
		TargetAgentIDs: []string{agent1, agent2, agent3},
		Strategy:       domain.StrategyRolling,
		WaveSize:       1,
		ActorID:        "ops-1",
		IdempotencyKey: "resume-cancel-1",
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	depID := created.Deployment.DeploymentID

	// Cannot resume when not PAUSED.
	if _, err := uc.Resume(ctx, ResumeDeploymentRequest{
		DeploymentID: depID, ActorID: "ops-1", IdempotencyKey: "res-bad",
	}); !errors.Is(err, domain.ErrDeploymentNotPaused) {
		t.Fatalf("expected ErrDeploymentNotPaused, got %v", err)
	}

	// Mark wave 0 dispatched with previous revision + active ownership.
	_, _ = uc.RecordTargetAssignOutcome(ctx, depID, agent1, domain.Assignment{
		AgentID: agent1, ManagedBy: domain.ManagedByManual, OwnerID: depID,
		DesiredHash: h1, PreviousRevisionID: ucRev2ID,
	}, nil)
	_ = assignStore.Upsert(ctx, domain.Assignment{
		AgentID: agent1, EnrollmentID: "e-1", ManagedBy: domain.ManagedByManual, OwnerID: depID,
		DesiredHash: h1, ReportedHash: h2, ReportedStatus: "FAILED", ReportedHealthy: false,
		PreviousRevisionID: ucRev2ID, LastError: "bad yaml",
	})

	// ListTargets filtered by assignment_state=ERROR returns only agent1 with hostname and can_rollback=true.
	errPage, err := uc.ListTargets(ctx, port.DeploymentTargetListQuery{
		DeploymentID:    depID,
		Limit:           50,
		AssignmentState: domain.AssignmentStateError,
	})
	if err != nil || len(errPage.Items) != 1 {
		t.Fatalf("ListTargets(ERROR) unexpected items=%+v err=%v", errPage.Items, err)
	}
	if errPage.Items[0].AgentID != agent1 || errPage.Items[0].Hostname != "web-prod-01" || !errPage.Items[0].CanRollback {
		t.Fatalf("unexpected enriched target: %+v", errPage.Items[0])
	}

	// ListTargets pagination limit=2 returns 2 items + cursor pointing to agent2.
	page1, err := uc.ListTargets(ctx, port.DeploymentTargetListQuery{DeploymentID: depID, Limit: 2})
	if err != nil || len(page1.Items) != 2 || page1.NextCursor != agent2 {
		t.Fatalf("ListTargets page1 unexpected: items=%d cursor=%q err=%v", len(page1.Items), page1.NextCursor, err)
	}
	page2, err := uc.ListTargets(ctx, port.DeploymentTargetListQuery{DeploymentID: depID, Limit: 2, Cursor: page1.NextCursor})
	if err != nil || len(page2.Items) != 1 || page2.Items[0].AgentID != agent3 || page2.NextCursor != "" {
		t.Fatalf("ListTargets page2 unexpected: items=%+v cursor=%q err=%v", page2.Items, page2.NextCursor, err)
	}

	// Pause and Resume advances to next queued wave (wave 1 = agent2).
	if err := store.UpdateDeploymentProgress(ctx, depID, domain.DeploymentStatusPaused, 0, "manual pause", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	resumed, err := uc.Resume(ctx, ResumeDeploymentRequest{
		DeploymentID: depID, ActorID: "ops-1", IdempotencyKey: "res-ok",
	})
	if err != nil || resumed.Status != domain.DeploymentStatusInProgress || resumed.PausedReason != "" || resumed.CurrentWave != 1 {
		t.Fatalf("Resume unexpected: %+v err=%v", resumed, err)
	}
	if len(runner.started) != 2 || len(runner.started[1].TargetAgentIDs) != 1 || runner.started[1].TargetAgentIDs[0] != agent2 {
		t.Fatalf("expected Resume to dispatch wave 1 [agent2], got %+v", runner.started)
	}

	// Cancel marks remaining QUEUED targets SKIPPED/DEPLOYMENT_CANCELLED and preserves DISPATCHED.
	cancelled, err := uc.Cancel(ctx, CancelDeploymentRequest{
		DeploymentID: depID, ActorID: "ops-1", IdempotencyKey: "cancel-ok",
	})
	if err != nil || cancelled.Status != domain.DeploymentStatusCancelled {
		t.Fatalf("Cancel unexpected: status=%s err=%v", cancelled.Status, err)
	}
	if cancelled.Summary.Queued != 0 || cancelled.Summary.Dispatched != 1 || cancelled.Summary.Skipped != 2 {
		t.Fatalf("Cancel summary unexpected: %+v", cancelled.Summary)
	}

	// Cannot cancel again once terminal.
	if _, err := uc.Cancel(ctx, CancelDeploymentRequest{
		DeploymentID: depID, ActorID: "ops-1", IdempotencyKey: "cancel-again",
	}); !errors.Is(err, domain.ErrDeploymentAlreadyTerminal) {
		t.Fatalf("expected ErrDeploymentAlreadyTerminal, got %v", err)
	}

	// List accepts CANCELLED filter.
	listed, err := uc.List(ctx, port.DeploymentListQuery{Status: domain.DeploymentStatusCancelled})
	if err != nil || len(listed.Items) != 1 || listed.Items[0].DeploymentID != depID {
		t.Fatalf("List(CANCELLED) unexpected: %+v err=%v", listed, err)
	}
	if !slices.Contains(audits, "fleet.deployment.resumed") || !slices.Contains(audits, "fleet.deployment.cancelled") {
		t.Fatalf("expected resumed and cancelled audit events, got %v", audits)
	}
}

func TestDeploymentUseCase_SingleWaveAutoRollback(t *testing.T) {
	h1 := strings.Repeat("a", 64)
	agent1 := "11111111-1111-4111-8111-111111111111"
	agent2 := "22222222-2222-4222-8222-222222222222"
	store := newMemDeploymentStore()
	assignStore := newFakeStore()
	revs := fakeRevisions{items: map[string]port.RevisionSnapshot{
		ucRev1ID: {RevisionID: ucRev1ID, SHA256: h1, RawYAML: "receivers:\n  nop:\n"},
	}}
	rollbackCalls := 0
	var depID string
	var auditDetails map[string]string
	uc := DeploymentUseCase{
		Revisions:   revs,
		Deployments: store,
		Assignments: assignStore,
		Runner:      &spyDeploymentRunner{},
		Reconciler: stubReconcilerDispatcher{
			getFn: func(_ context.Context, agentID string) (domain.Assignment, error) {
				return domain.Assignment{
					AgentID:   agentID,
					ManagedBy: domain.ManagedByManual,
					OwnerID:   depID,
				}, nil
			},
			rollbackFn: func(_ context.Context, _ port.RollbackCommand) (domain.Assignment, error) {
				rollbackCalls++
				return domain.Assignment{}, nil
			},
		},
		Audit: func(_ context.Context, action, _, _ string, details map[string]string) {
			if action == "fleet.deployment.auto_rolled_back" {
				auditDetails = details
			}
		},
	}

	created, err := uc.Create(context.Background(), CreateDeploymentRequest{
		RevisionID:              ucRev1ID,
		TargetAgentIDs:          []string{agent1, agent2},
		Strategy:                domain.StrategyImmediate,
		AutoRollback:            true,
		FailureThresholdPercent: 50,
		ActorID:                 "ops-1",
		IdempotencyKey:          "single-wave-rb-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	depID = created.Deployment.DeploymentID
	_, _ = uc.RecordTargetAssignOutcome(context.Background(), depID, agent1, domain.Assignment{
		AgentID: agent1, ManagedBy: domain.ManagedByManual, OwnerID: depID, PreviousRevisionID: ucRev2ID,
	}, nil)
	_, _ = uc.RecordTargetAssignOutcome(context.Background(), depID, agent2, domain.Assignment{
		AgentID: agent2, ManagedBy: domain.ManagedByManual, OwnerID: depID, PreviousRevisionID: ucRev2ID,
	}, nil)
	_ = assignStore.Upsert(context.Background(), domain.Assignment{
		AgentID: agent1, DesiredHash: h1, ReportedStatus: "FAILED", LastError: "bad config", UpdatedAt: time.Now().UTC(),
	})

	progressed, err := uc.AdvanceScheduledAndWaves(context.Background())
	if err != nil || progressed != 1 {
		t.Fatalf("expected single-wave auto-rollback to progress, got progressed=%d err=%v", progressed, err)
	}
	got, _ := store.GetByID(context.Background(), depID)
	if got.Status != domain.DeploymentStatusRolledBack || rollbackCalls != 2 || auditDetails["rolled_back_count"] != "2" {
		t.Fatalf("unexpected rollback state: status=%s calls=%d audit=%v", got.Status, rollbackCalls, auditDetails)
	}

	// Verify settled single-wave AutoRollback deployment transitions to COMPLETED (no ListActiveStaged starvation).
	createdOK, err := uc.Create(context.Background(), CreateDeploymentRequest{
		RevisionID:              ucRev1ID,
		TargetAgentIDs:          []string{agent1},
		Strategy:                domain.StrategyImmediate,
		AutoRollback:            true,
		FailureThresholdPercent: 50,
		ActorID:                 "ops-1",
		IdempotencyKey:          "single-wave-ok-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	okDepID := createdOK.Deployment.DeploymentID
	_, _ = uc.RecordTargetAssignOutcome(context.Background(), okDepID, agent1, domain.Assignment{
		AgentID: agent1, ManagedBy: domain.ManagedByManual, OwnerID: okDepID, PreviousRevisionID: ucRev2ID,
	}, nil)
	_ = assignStore.Upsert(context.Background(), domain.Assignment{
		AgentID: agent1, DesiredHash: h1, ReportedHash: h1, ReportedStatus: "APPLIED", ReportedHealthy: true, UpdatedAt: time.Now().UTC(),
	})
	if _, err := uc.AdvanceScheduledAndWaves(context.Background()); err != nil {
		t.Fatal(err)
	}
	gotOK, _ := store.GetByID(context.Background(), okDepID)
	if gotOK.Status != domain.DeploymentStatusCompleted {
		t.Fatalf("expected settled single-wave AutoRollback deployment COMPLETED, got %s", gotOK.Status)
	}
}

type casLostDeploymentStore struct {
	*memDeploymentStore
	casCalls int
}

func (s *casLostDeploymentStore) CompareAndUpdateProgress(
	_ context.Context,
	_ string,
	_ domain.DeploymentStatus,
	_ int,
	_ domain.DeploymentStatus,
	_ int,
	_ string,
	_ time.Time,
) (bool, error) {
	s.casCalls++
	return false, nil
}

func TestDeploymentUseCase_AutoRollbackSkippedOnCASLost(t *testing.T) {
	h1 := strings.Repeat("b", 64)
	agent1 := "11111111-1111-4111-8111-111111111111"
	store := &casLostDeploymentStore{memDeploymentStore: newMemDeploymentStore()}
	assignStore := newFakeStore()
	rollbackCalls := 0
	var depID string
	var auditCalls int
	uc := DeploymentUseCase{
		Revisions: fakeRevisions{items: map[string]port.RevisionSnapshot{
			ucRev1ID: {RevisionID: ucRev1ID, SHA256: h1, RawYAML: "receivers:\n  nop:\n"},
		}},
		Deployments: store,
		Assignments: assignStore,
		Runner:      &spyDeploymentRunner{},
		Reconciler: stubReconcilerDispatcher{
			getFn: func(_ context.Context, agentID string) (domain.Assignment, error) {
				return domain.Assignment{
					AgentID:   agentID,
					ManagedBy: domain.ManagedByManual,
					OwnerID:   depID,
				}, nil
			},
			rollbackFn: func(_ context.Context, _ port.RollbackCommand) (domain.Assignment, error) {
				rollbackCalls++
				return domain.Assignment{}, nil
			},
		},
		Audit: func(_ context.Context, action, _, _ string, _ map[string]string) {
			if action == "fleet.deployment.auto_rolled_back" {
				auditCalls++
			}
		},
	}

	created, err := uc.Create(context.Background(), CreateDeploymentRequest{
		RevisionID:              ucRev1ID,
		TargetAgentIDs:          []string{agent1},
		Strategy:                domain.StrategyImmediate,
		AutoRollback:            true,
		FailureThresholdPercent: 50,
		ActorID:                 "ops-1",
		IdempotencyKey:          "cas-lost-rb-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	depID = created.Deployment.DeploymentID
	_, _ = uc.RecordTargetAssignOutcome(context.Background(), depID, agent1, domain.Assignment{
		AgentID: agent1, ManagedBy: domain.ManagedByManual, OwnerID: depID, PreviousRevisionID: ucRev2ID,
	}, nil)
	_ = assignStore.Upsert(context.Background(), domain.Assignment{
		AgentID: agent1, DesiredHash: h1, ReportedStatus: "FAILED", LastError: "bad config", UpdatedAt: time.Now().UTC(),
	})

	progressed, err := uc.AdvanceScheduledAndWaves(context.Background())
	if err != nil {
		t.Fatalf("AdvanceScheduledAndWaves returned error: %v", err)
	}
	if progressed != 0 || store.casCalls != 1 || rollbackCalls != 0 || auditCalls != 0 {
		t.Fatalf("expected CAS loss to skip rollback and audit, got progressed=%d casCalls=%d rollbackCalls=%d auditCalls=%d",
			progressed, store.casCalls, rollbackCalls, auditCalls)
	}
}

func TestDeploymentUseCase_AutoRollbackReportsFailedCountInAuditAndReason(t *testing.T) {
	h1 := strings.Repeat("c", 64)
	agent1 := "11111111-1111-4111-8111-111111111111"
	agent2 := "22222222-2222-4222-8222-222222222222"
	store := newMemDeploymentStore()
	assignStore := newFakeStore()
	var depID string
	var auditDetails map[string]string
	uc := DeploymentUseCase{
		Revisions: fakeRevisions{items: map[string]port.RevisionSnapshot{
			ucRev1ID: {RevisionID: ucRev1ID, SHA256: h1, RawYAML: "receivers:\n  nop:\n"},
		}},
		Deployments: store,
		Assignments: assignStore,
		Runner:      &spyDeploymentRunner{},
		Reconciler: stubReconcilerDispatcher{
			getFn: func(_ context.Context, agentID string) (domain.Assignment, error) {
				return domain.Assignment{
					AgentID:   agentID,
					ManagedBy: domain.ManagedByManual,
					OwnerID:   depID,
				}, nil
			},
			rollbackFn: func(_ context.Context, cmd port.RollbackCommand) (domain.Assignment, error) {
				if cmd.AgentID == agent2 {
					return domain.Assignment{}, errors.New("agent unreachable")
				}
				return domain.Assignment{}, nil
			},
		},
		Audit: func(_ context.Context, action, _, _ string, details map[string]string) {
			if action == "fleet.deployment.auto_rolled_back" {
				auditDetails = details
			}
		},
	}

	created, err := uc.Create(context.Background(), CreateDeploymentRequest{
		RevisionID:              ucRev1ID,
		TargetAgentIDs:          []string{agent1, agent2},
		Strategy:                domain.StrategyImmediate,
		AutoRollback:            true,
		FailureThresholdPercent: 50,
		ActorID:                 "ops-1",
		IdempotencyKey:          "rb-partial-err-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	depID = created.Deployment.DeploymentID
	_, _ = uc.RecordTargetAssignOutcome(context.Background(), depID, agent1, domain.Assignment{
		AgentID: agent1, ManagedBy: domain.ManagedByManual, OwnerID: depID, PreviousRevisionID: ucRev2ID,
	}, nil)
	_, _ = uc.RecordTargetAssignOutcome(context.Background(), depID, agent2, domain.Assignment{
		AgentID: agent2, ManagedBy: domain.ManagedByManual, OwnerID: depID, PreviousRevisionID: ucRev2ID,
	}, nil)
	_ = assignStore.Upsert(context.Background(), domain.Assignment{
		AgentID: agent1, DesiredHash: h1, ReportedStatus: "FAILED", LastError: "bad config", UpdatedAt: time.Now().UTC(),
	})

	progressed, err := uc.AdvanceScheduledAndWaves(context.Background())
	if err != nil || progressed != 1 {
		t.Fatalf("expected rollback progression, got progressed=%d err=%v", progressed, err)
	}
	got, _ := store.GetByID(context.Background(), depID)
	if auditDetails["rolled_back_count"] != "1" || auditDetails["rollback_failed_count"] != "1" {
		t.Fatalf("expected rolled_back_count=1 and rollback_failed_count=1, got %v", auditDetails)
	}
	if !strings.Contains(got.PausedReason, "1 rolled back, 1 rollback failed") {
		t.Fatalf("expected persisted PausedReason to include rollback counts, got %q", got.PausedReason)
	}
}
