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

	// 1. Assign v1 -> DESIRED must exist in store before OpAMP push runs, then transitions to RECEIVED.
	a, err := uc.Assign(context.Background(), port.AssignCommand{AgentID: ucAgentID, RevisionID: ucRev1ID, ActorID: "admin-1"})
	if err != nil {
		t.Fatalf("Assign v1 failed: %v", err)
	}
	if delivery.seenState != domain.AssignmentStateDesired {
		t.Fatalf("expected DESIRED persisted before OpAMP push, saw %s", delivery.seenState)
	}
	if a.State != domain.AssignmentStateReceived {
		t.Fatalf("expected RECEIVED after push, got %s", a.State)
	}

	// 2. Message N: APPLIED, Message N+1: EffectiveConfig + Healthy -> EFFECTIVE.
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
	if err != nil || !changed || updated.State != domain.AssignmentStateEffective {
		t.Fatalf("expected EFFECTIVE convergence, got state=%s changed=%v err=%v", updated.State, changed, err)
	}

	// 3. Assign v2 -> fails on agent -> Rollback restores v1.
	a2, err := uc.Assign(context.Background(), port.AssignCommand{AgentID: ucAgentID, RevisionID: ucRev2ID, ActorID: "admin-1"})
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
	if rb.DesiredRevisionID != ucRev1ID || rb.State != domain.AssignmentStateReceived || delivery.pushedCount != 3 {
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
		Delivery:  &fakeDelivery{compat: port.CompatibilityCheck{Live: true, OS: "windows"}},
		Store:     store,
	}
	if _, err := ucWin.Assign(context.Background(), port.AssignCommand{AgentID: ucAgentID, RevisionID: ucRev1ID, ActorID: "admin-1"}); !errors.Is(err, domain.ErrIncompatibleRuntime) {
		t.Fatalf("expected non-Linux rejection, got %v", err)
	}
}
