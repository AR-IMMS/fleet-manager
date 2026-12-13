package usecase

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
)

const (
	ucAgentID = "11111111-1111-4111-8111-111111111111"
	ucRev1ID  = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	ucRev2ID  = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
)

type fakeRevisions struct {
	items map[string]port.RevisionSnapshot
}

func (f fakeRevisions) GetValidatedRevision(_ context.Context, id string) (port.RevisionSnapshot, error) {
	rev, ok := f.items[id]
	if !ok {
		return port.RevisionSnapshot{}, domain.ErrRevisionNotFound
	}
	return rev, nil
}

type fakeDelivery struct {
	compat      port.CompatibilityCheck
	pushErr     error
	pushedCount int
	lastYAML    string
	storeOnPush *fakeStore // asserts DESIRED is already persisted when PushRemoteConfig runs
	seenState   domain.AssignmentState
}

func (f *fakeDelivery) CheckLiveCompatibility(context.Context, string, []port.RevisionComponent) (port.CompatibilityCheck, error) {
	return f.compat, nil
}

func (f *fakeDelivery) PushRemoteConfig(ctx context.Context, agentID, _ string, _ []byte, rawYAML []byte) error {
	f.pushedCount++
	f.lastYAML = string(rawYAML)
	if f.storeOnPush != nil {
		if stored, err := f.storeOnPush.GetByAgentID(ctx, agentID); err == nil {
			f.seenState = stored.State
		}
	}
	return f.pushErr
}

type fakeStore struct {
	byAgent map[string]domain.Assignment
}

func newFakeStore() *fakeStore {
	return &fakeStore{byAgent: map[string]domain.Assignment{}}
}

func (s *fakeStore) GetByAgentID(_ context.Context, id string) (domain.Assignment, error) {
	a, ok := s.byAgent[id]
	if !ok {
		return domain.Assignment{}, domain.ErrAssignmentNotFound
	}
	return a, nil
}

func (s *fakeStore) Upsert(_ context.Context, a domain.Assignment) error {
	s.byAgent[a.AgentID] = a
	return nil
}

func (s *fakeStore) ListPolicyManaged(context.Context) ([]domain.Assignment, error) {
	var out []domain.Assignment
	for _, a := range s.byAgent {
		if a.ManagedBy == domain.ManagedByPolicy {
			out = append(out, a)
		}
	}
	return out, nil
}

func (s *fakeStore) ListPending(context.Context) ([]domain.Assignment, error) {
	var out []domain.Assignment
	for _, a := range s.byAgent {
		if a.DeriveState() == domain.AssignmentStatePending {
			out = append(out, a)
		}
	}
	return out, nil
}

func (s *fakeStore) FindByAgentIDs(_ context.Context, agentIDs []string) (map[string]domain.Assignment, error) {
	out := make(map[string]domain.Assignment, len(agentIDs))
	for _, id := range agentIDs {
		if a, ok := s.byAgent[id]; ok {
			out[id] = a
		}
	}
	return out, nil
}

func TestAssignPersistsDesiredBeforePushAndConvergesThenRollsBack(t *testing.T) {
	h1 := strings.Repeat("1", 64)
	h2 := strings.Repeat("2", 64)
	store := newFakeStore()
	revs := fakeRevisions{items: map[string]port.RevisionSnapshot{
		ucRev1ID: {RevisionID: ucRev1ID, SHA256: h1, RawYAML: "receivers:\n  otlp:\n"},
		ucRev2ID: {RevisionID: ucRev2ID, SHA256: h2, RawYAML: "receivers:\n  nop:\n"},
	}}
	delivery := &fakeDelivery{
		compat:      port.CompatibilityCheck{EnrollmentID: "enroll-1", Live: true, OS: "linux", Compatible: true},
		storeOnPush: store,
	}
	now := time.Date(2026, 12, 8, 15, 0, 0, 0, time.UTC)
	uc := AgentReconcilerUseCase{Revisions: revs, Delivery: delivery, Store: store, Now: func() time.Time { return now }}

	// 1. Assign v1 -> PENDING must exist in store before OpAMP push runs.
	a, err := uc.Assign(context.Background(), port.AssignCommand{AgentID: ucAgentID, RevisionID: ucRev1ID, ActorID: "admin-1"})
	if err != nil {
		t.Fatalf("Assign v1 failed: %v", err)
	}
	if delivery.seenState != domain.AssignmentStatePending {
		t.Fatalf("expected PENDING persisted before OpAMP push, saw %s", delivery.seenState)
	}
	if a.State != domain.AssignmentStatePending {
		t.Fatalf("expected PENDING after push, got %s", a.State)
	}

	// 2. Message N: APPLIED, Message N+1: EffectiveConfig + Healthy -> CONVERGED.
	_, changed, err := uc.OnAgentStatus(context.Background(), port.StatusNotification{
		AgentID: ucAgentID,
		Report:  domain.StatusReport{EnrollmentID: "enroll-1", HasRemoteConfigStatus: true, ReportedHashHex: h1, Status: "APPLIED", ReportedAt: now},
	})
	if err != nil || !changed {
		t.Fatalf("OnAgentStatus APPLIED failed: changed=%v err=%v", changed, err)
	}
	updated, changed, err := uc.OnAgentStatus(context.Background(), port.StatusNotification{
		AgentID: ucAgentID,
		Report: domain.StatusReport{
			EnrollmentID:           "enroll-1",
			EffectiveConfigPresent: true,
			EffectiveConfigHashHex: strings.Repeat("e", 64),
			CurrentHealthy:         true,
			ReportedAt:             now.Add(time.Second),
		},
	})
	if err != nil || !changed || updated.State != domain.AssignmentStateConverged {
		t.Fatalf("expected CONVERGED status, got state=%s changed=%v err=%v", updated.State, changed, err)
	}

	// 3. Assign v2 -> fails on agent -> Rollback restores v1.
	a2, err := uc.Assign(context.Background(), port.AssignCommand{AgentID: ucAgentID, RevisionID: ucRev2ID, ActorID: "admin-1", ForceOverride: true})
	if err != nil || a2.PreviousRevisionID != ucRev1ID {
		t.Fatalf("Assign v2 failed: %+v err=%v", a2, err)
	}
	if _, _, err := uc.OnAgentStatus(context.Background(), port.StatusNotification{
		AgentID: ucAgentID,
		Report: domain.StatusReport{
			EnrollmentID:          "enroll-1",
			HasRemoteConfigStatus: true,
			ReportedHashHex:       h2,
			Status:                "FAILED",
			ErrorMessage:          "runtime exporter error",
			ReportedAt:            now.Add(2 * time.Second),
		},
	}); err != nil {
		t.Fatal(err)
	}

	rb, err := uc.Rollback(context.Background(), port.RollbackCommand{AgentID: ucAgentID, ActorID: "admin-1"})
	if err != nil {
		t.Fatalf("Rollback failed: %v", err)
	}
	if rb.DesiredRevisionID != ucRev1ID || rb.State != domain.AssignmentStatePending || delivery.pushedCount != 3 {
		t.Fatalf("unexpected Rollback result: %+v pushed=%d", rb, delivery.pushedCount)
	}
}

func TestAssignRejectsIncompatibleOrOfflineBeforePersisting(t *testing.T) {
	store := newFakeStore()
	revs := fakeRevisions{items: map[string]port.RevisionSnapshot{
		ucRev1ID: {RevisionID: ucRev1ID, SHA256: strings.Repeat("1", 64), RawYAML: "receivers:\n  otlp:\n"},
	}}
	ucOffline := AgentReconcilerUseCase{
		Revisions: revs,
		Delivery:  &fakeDelivery{compat: port.CompatibilityCheck{Live: false}},
		Store:     store,
	}
	if _, err := ucOffline.Assign(context.Background(), port.AssignCommand{AgentID: ucAgentID, RevisionID: ucRev1ID, ActorID: "admin-1"}); !errors.Is(err, domain.ErrAgentOffline) {
		t.Fatalf("expected ErrAgentOffline, got %v", err)
	}
	if len(store.byAgent) != 0 {
		t.Fatalf("store must stay empty when offline")
	}

	ucWin := AgentReconcilerUseCase{
		Revisions: revs,
		Delivery:  &fakeDelivery{compat: port.CompatibilityCheck{EnrollmentID: "enroll-1", Live: true, OS: "windows", Compatible: true}},
		Store:     store,
	}
	if _, err := ucWin.Assign(context.Background(), port.AssignCommand{AgentID: ucAgentID, RevisionID: ucRev1ID, ActorID: "admin-1"}); err != nil {
		t.Fatalf("expected windows target to be allowed, got %v", err)
	}

	ucDarwin := AgentReconcilerUseCase{
		Revisions: revs,
		Delivery:  &fakeDelivery{compat: port.CompatibilityCheck{Live: true, OS: "darwin"}},
		Store:     store,
	}
	if _, err := ucDarwin.Assign(context.Background(), port.AssignCommand{AgentID: ucAgentID, RevisionID: ucRev1ID, ActorID: "admin-1", ForceOverride: true}); !errors.Is(err, domain.ErrIncompatibleRuntime) {
		t.Fatalf("expected unsupported OS rejection, got %v", err)
	}
}

func TestOnAgentConnectedSupersedesOlderPendingAndSyncsConvergence(t *testing.T) {
	now := time.Date(2026, 12, 9, 1, 0, 0, 0, time.UTC)
	h1 := strings.Repeat("1", 64)
	h2 := strings.Repeat("2", 64)
	depStore := newMemDeploymentStore()
	assignStore := newFakeStore()
	revs := fakeRevisions{items: map[string]port.RevisionSnapshot{
		ucRev1ID: {RevisionID: ucRev1ID, SHA256: h1, RawYAML: "receivers:\n  nop:\n"},
		ucRev2ID: {RevisionID: ucRev2ID, SHA256: h2, RawYAML: "receivers:\n  otlp:\n"},
	}}
	delivery := &fakeDelivery{
		compat: port.CompatibilityCheck{EnrollmentID: "enroll-1", Live: false},
	}
	uc := AgentReconcilerUseCase{
		Revisions:   revs,
		Delivery:    delivery,
		Store:       assignStore,
		Deployments: depStore,
		Now:         func() time.Time { return now },
	}

	depOldID := "11111111-aaaa-4111-8111-111111111111"
	depNewID := "22222222-bbbb-4222-8222-222222222222"
	depOld, _ := domain.NewDeployment(depOldID, "k1", domain.RevisionTarget{RevisionID: ucRev1ID, SHA256: h1}, []string{ucAgentID}, false, "ops", now)
	depNew, _ := domain.NewDeployment(depNewID, "k2", domain.RevisionTarget{RevisionID: ucRev2ID, SHA256: h2}, []string{ucAgentID}, false, "ops", now.Add(time.Second))
	_, _, _ = depStore.CreateOrGetByIdempotencyKey(context.Background(), depOld)
	_, _, _ = depStore.CreateOrGetByIdempotencyKey(context.Background(), depNew)
	_, _, _ = depStore.UpdateTarget(context.Background(), depOldID, ucAgentID, port.DeploymentTargetUpdate{State: domain.TargetStatePendingOffline, UpdatedAt: now})
	_, _, _ = depStore.UpdateTarget(context.Background(), depNewID, ucAgentID, port.DeploymentTargetUpdate{State: domain.TargetStatePendingOffline, UpdatedAt: now.Add(time.Second)})

	// 1. Offline MANUAL agent still returns ErrOwnedByManual before offline check.
	assignStore.byAgent[ucAgentID] = domain.Assignment{
		AgentID:           ucAgentID,
		ManagedBy:         domain.ManagedByManual,
		DesiredRevisionID: ucRev1ID,
		DesiredHash:       h1,
		ReportedHash:      h1,
		ReportedStatus:    "APPLIED",
		ReportedHealthy:   true,
		State:             domain.AssignmentStateConverged,
	}
	if _, err := uc.Assign(context.Background(), port.AssignCommand{
		AgentID: ucAgentID, RevisionID: ucRev2ID, ManagedBy: domain.ManagedByManual, OwnerID: depNewID, ActorID: "ops", DeferIfOffline: true,
	}); !errors.Is(err, domain.ErrOwnedByManual) {
		t.Fatalf("expected ErrOwnedByManual even while offline, got %v", err)
	}
	delete(assignStore.byAgent, ucAgentID)

	// 2. Connect Message 1 with INCOMPLETE_COMPONENTS keeps PENDING_OFFLINE without superseding yet? Wait: let's reconnect with full components!
	delivery.compat = port.CompatibilityCheck{EnrollmentID: "enroll-1", Live: true, OS: "linux", Compatible: true}
	resumed, err := uc.OnAgentConnected(context.Background(), port.AgentConnectedNotification{
		AgentID: ucAgentID, EnrollmentID: "enroll-1", ComponentsComplete: true, ConnectedAt: now.Add(2 * time.Second),
	})
	if err != nil || !resumed || delivery.pushedCount != 1 {
		t.Fatalf("expected OnAgentConnected resume push, resumed=%v pushed=%d err=%v", resumed, delivery.pushedCount, err)
	}
	gotOld, _ := depStore.GetByID(context.Background(), depOldID)
	gotNew, _ := depStore.GetByID(context.Background(), depNewID)
	if gotOld.Targets[0].State != domain.TargetStateSkipped || gotOld.Targets[0].SkipReason != domain.SkipReasonSupersededByNewerDeployment {
		t.Fatalf("expected older deployment superseded, got %+v", gotOld.Targets[0])
	}
	if gotNew.Targets[0].State != domain.TargetStateInProgress {
		t.Fatalf("expected newer deployment target IN_PROGRESS after push, got %+v", gotNew.Targets[0])
	}

	// 3. Convergence via OnAgentStatus propagates EFFECTIVE to depNew.
	_, _, err = uc.OnAgentStatus(context.Background(), port.StatusNotification{
		AgentID: ucAgentID,
		Report: domain.StatusReport{
			EnrollmentID:           "enroll-1",
			HasRemoteConfigStatus:  true,
			ReportedHashHex:        h2,
			Status:                 "APPLIED",
			EffectiveConfigPresent: true,
			EffectiveConfigHashHex: strings.Repeat("e", 64),
			CurrentHealthy:         true,
			ReportedAt:             now.Add(3 * time.Second),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	gotNew, _ = depStore.GetByID(context.Background(), depNewID)
	if gotNew.Targets[0].State != domain.TargetStateEffective || gotNew.Status != domain.DeploymentStatusCompleted {
		t.Fatalf("expected deployment COMPLETED with target EFFECTIVE, got dep=%+v", gotNew)
	}
}
