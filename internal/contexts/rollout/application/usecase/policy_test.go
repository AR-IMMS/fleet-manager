package usecase

import (
	"context"
	"errors"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
	"github.com/AR-IMMS/fleet-manager/internal/shared/brancherr"
)

type memPolicyStore struct {
	byID map[string]domain.Policy
}

func newMemPolicyStore() *memPolicyStore {
	return &memPolicyStore{byID: make(map[string]domain.Policy)}
}

func (s *memPolicyStore) Create(_ context.Context, p domain.Policy) error {
	for _, existing := range s.byID {
		if existing.Name == p.Name {
			return domain.ErrPolicyNameConflict
		}
	}
	s.byID[p.PolicyID] = p.Clone()
	return nil
}

func (s *memPolicyStore) GetByID(_ context.Context, id string) (domain.Policy, error) {
	p, ok := s.byID[id]
	if !ok {
		return domain.Policy{}, domain.ErrPolicyNotFound
	}
	return p.Clone(), nil
}

func (s *memPolicyStore) List(_ context.Context, q port.PolicyListQuery) (port.PolicyPage, error) {
	var items []domain.Policy
	for _, p := range s.byID {
		if q.HasEnabled && p.Enabled != q.Enabled {
			continue
		}
		items = append(items, p.Clone())
	}
	return port.PolicyPage{Items: items}, nil
}

func (s *memPolicyStore) ListEnabled(context.Context) ([]domain.Policy, error) {
	var out []domain.Policy
	for _, p := range s.byID {
		if p.Enabled {
			out = append(out, p.Clone())
		}
	}
	return out, nil
}

func (s *memPolicyStore) Update(_ context.Context, p domain.Policy) error {
	if _, ok := s.byID[p.PolicyID]; !ok {
		return domain.ErrPolicyNotFound
	}
	s.byID[p.PolicyID] = p.Clone()
	return nil
}

func (s *memPolicyStore) Delete(_ context.Context, id string) error {
	if _, ok := s.byID[id]; !ok {
		return domain.ErrPolicyNotFound
	}
	delete(s.byID, id)
	return nil
}

type memAgentDir struct {
	agents map[string]port.LiveAgent
}

func (d *memAgentDir) ListAgents() []port.LiveAgent {
	out := make([]port.LiveAgent, 0, len(d.agents))
	for _, a := range d.agents {
		out = append(out, a)
	}
	return out
}

func (d *memAgentDir) GetAgent(id string) (port.LiveAgent, bool) {
	a, ok := d.agents[id]
	return a, ok
}

type stubPolicyDispatcher struct {
	store     *fakeStore
	uc        AgentReconcilerUseCase
	assignCnt int
	assignErr error
}

func (d *stubPolicyDispatcher) Assign(ctx context.Context, cmd port.AssignCommand) (domain.Assignment, error) {
	d.assignCnt++
	if d.assignErr != nil {
		return domain.Assignment{}, d.assignErr
	}
	return d.uc.Assign(ctx, cmd)
}

func (d *stubPolicyDispatcher) Rollback(ctx context.Context, cmd port.RollbackCommand) (domain.Assignment, error) {
	return d.uc.Rollback(ctx, cmd)
}

func (d *stubPolicyDispatcher) ReleaseManual(ctx context.Context, cmd port.ReleaseManualCommand) (domain.Assignment, error) {
	return d.uc.ReleaseManual(ctx, cmd)
}

func (d *stubPolicyDispatcher) MarkConflict(ctx context.Context, cmd port.MarkConflictCommand) (domain.Assignment, error) {
	return d.uc.MarkConflict(ctx, cmd)
}

func (d *stubPolicyDispatcher) RecordDriftFailure(ctx context.Context, cmd port.RecordDriftFailureCommand) (domain.Assignment, error) {
	return d.uc.RecordDriftFailure(ctx, cmd)
}

func (d *stubPolicyDispatcher) ResetDriftFailures(ctx context.Context, cmd port.ResetDriftFailuresCommand) (domain.Assignment, error) {
	return d.uc.ResetDriftFailures(ctx, cmd)
}

func (d *stubPolicyDispatcher) GetAssignment(ctx context.Context, id string) (domain.Assignment, error) {
	return d.uc.GetAssignment(ctx, id)
}

func (d *stubPolicyDispatcher) NotifyStatus(ctx context.Context, n port.StatusNotification) error {
	_, _, err := d.uc.OnAgentStatus(ctx, n)
	return err
}

func (d *stubPolicyDispatcher) NotifyAgentConnected(ctx context.Context, n port.AgentConnectedNotification) error {
	_, err := d.uc.OnAgentConnected(ctx, n)
	return err
}

func TestPolicyEngineManualPrecedenceConflictAndDriftCircuitBreaker(t *testing.T) {
	agentID := "99999999-9999-4999-8999-999999999999"
	manualAgentID := "88888888-8888-4888-8888-888888888888"
	rev1 := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa1"
	rev2 := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa2"
	hash1 := strings.Repeat("1", 64)
	hash2 := strings.Repeat("2", 64)
	effHash1 := strings.Repeat("e", 64)

	revs := fakeRevisions{items: map[string]port.RevisionSnapshot{
		rev1: {RevisionID: rev1, SHA256: hash1, RawYAML: "service:\n"},
		rev2: {RevisionID: rev2, SHA256: hash2, RawYAML: "service:\n"},
	}}
	assignStore := &fakeStore{byAgent: map[string]domain.Assignment{
		manualAgentID: {
			AgentID:           manualAgentID,
			EnrollmentID:      "enroll-manual",
			ManagedBy:         domain.ManagedByManual,
			OwnerID:           "admin-0",
			DesiredRevisionID: rev1,
			DesiredHash:       hash1,
			EffectiveHash:     effHash1,
			State:             domain.AssignmentStateEffective,
		},
	}}
	delivery := &fakeDelivery{compat: port.CompatibilityCheck{EnrollmentID: "enroll-1", Live: true, OS: "linux", Compatible: true}}
	uc := AgentReconcilerUseCase{Revisions: revs, Delivery: delivery, Store: assignStore, MaxConsecutiveDriftFailures: 3}
	disp := &stubPolicyDispatcher{store: assignStore, uc: uc}
	agents := &memAgentDir{agents: map[string]port.LiveAgent{
		agentID:       {AgentID: agentID, EnrollmentID: "enroll-1", OS: "linux", Env: "prod", ComponentsComplete: true},
		manualAgentID: {AgentID: manualAgentID, EnrollmentID: "enroll-manual", OS: "linux", Env: "prod", ComponentsComplete: true},
	}}
	policyStore := newMemPolicyStore()
	policyUC := PolicyUseCase{Policies: policyStore, Revisions: revs, Agents: agents, Store: assignStore, Reconciler: disp}

	// Branch guards.
	var be *brancherr.BranchError
	if _, err := policyUC.Create(context.Background(), CreatePolicyRequest{Name: "b1", Selector: map[string]string{"os": "linux"}, DesiredRevisionID: rev1, Enabled: true, ActorID: "a", SelectorCEL: "os == 'linux'"}); !errors.As(err, &be) || be.Tag != "BRANCH[G07-P01-ComplexCELSelector]" {
		t.Fatalf("expected ComplexCELSelector branch, got %v", err)
	}
	if _, err := policyUC.Create(context.Background(), CreatePolicyRequest{Name: "b2", Selector: map[string]string{"os": "linux"}, DesiredRevisionID: rev1, Enabled: true, ActorID: "a", Priority: 10}); !errors.As(err, &be) || be.Tag != "BRANCH[G07-P01-PolicyPriorityAndMergeEngine]" {
		t.Fatalf("expected PolicyPriorityAndMergeEngine branch, got %v", err)
	}
	if _, err := policyUC.Create(context.Background(), CreatePolicyRequest{Name: "b3", Selector: map[string]string{"os": "linux"}, DesiredRevisionID: rev1, Enabled: true, ActorID: "a", RemediationScript: "rm -rf /"}); !errors.As(err, &be) || be.Tag != "BRANCH[G07-P02-CustomRemediationScripts]" {
		t.Fatalf("expected CustomRemediationScripts branch, got %v", err)
	}

	// Create Policy A -> applies rev1 to agentID, respects MANUAL on manualAgentID.
	resA, err := policyUC.Create(context.Background(), CreatePolicyRequest{
		Name:              "prod-linux-a",
		Selector:          map[string]string{"os": "linux", "env": "prod"},
		DesiredRevisionID: rev1,
		Enabled:           true,
		ActorID:           "admin-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resA.MatchedAgents) != 1 || resA.MatchedAgents[0] != agentID || len(resA.OverriddenManualAgents) != 1 || resA.OverriddenManualAgents[0] != manualAgentID {
		t.Fatalf("unexpected Policy A summary: %+v", resA)
	}
	a1, _ := assignStore.GetByAgentID(context.Background(), agentID)
	if a1.ManagedBy != domain.ManagedByPolicy || a1.State != domain.AssignmentStateReceived || a1.DesiredRevisionID != rev1 {
		t.Fatalf("expected POLICY/RECEIVED rev1, got %+v", a1)
	}
	// MANUAL stays untouched.
	m1, _ := assignStore.GetByAgentID(context.Background(), manualAgentID)
	if m1.ManagedBy != domain.ManagedByManual || m1.DesiredRevisionID != rev1 {
		t.Fatalf("MANUAL assignment was illegally overwritten: %+v", m1)
	}

	// Simulate convergence of agentID to EFFECTIVE with effHash1.
	a1.State = domain.AssignmentStateEffective
	a1.EffectiveHash = effHash1
	a1.ReportedHash = hash1
	_ = assignStore.Upsert(context.Background(), a1)

	// Create overlapping Policy B targeting rev2 -> fail-safe CONFLICT without pushing rev2.
	pushesBeforeConflict := delivery.pushedCount
	resB, err := policyUC.Create(context.Background(), CreatePolicyRequest{
		Name:              "prod-linux-b",
		Selector:          map[string]string{"env": "prod"},
		DesiredRevisionID: rev2,
		Enabled:           true,
		ActorID:           "admin-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resB.ConflictAgents) != 1 || resB.ConflictAgents[0] != agentID {
		t.Fatalf("expected agentID in ConflictAgents, got %+v", resB)
	}
	if delivery.pushedCount != pushesBeforeConflict {
		t.Fatalf("CONFLICT must not push config over OpAMP; before=%d after=%d", pushesBeforeConflict, delivery.pushedCount)
	}
	aConflict, _ := assignStore.GetByAgentID(context.Background(), agentID)
	if aConflict.State != domain.AssignmentStateConflict || aConflict.DesiredRevisionID != rev1 {
		t.Fatalf("expected CONFLICT retaining rev1, got %+v", aConflict)
	}

	// Delete Policy B -> conflict resolves cleanly on next evaluation / sweep -> restore EFFECTIVE baseline.
	_ = policyUC.Delete(context.Background(), resB.Policy.PolicyID, "admin-1")
	aRestored, _ := assignStore.GetByAgentID(context.Background(), agentID)
	aRestored.State = domain.AssignmentStateEffective
	aRestored.EffectiveHash = effHash1
	aRestored.ReportedHash = hash1
	_ = assignStore.Upsert(context.Background(), aRestored)

	// RunPeriodicSweep must skip in-flight (DESIRED/RECEIVED/APPLYING/APPLIED), CONFLICT, and DRIFT_RECONCILE_HALTED.
	driftUC := DriftReconcilerUseCase{
		Store:                  assignStore,
		Agents:                 agents,
		Reconciler:             disp,
		Policies:               policyUC,
		MaxConsecutiveFailures: 3,
		RetryBackoff:           0,
	}
	inflight := maps.Clone(map[string]domain.AssignmentState{
		"in-flight-desired":  domain.AssignmentStateDesired,
		"in-flight-received": domain.AssignmentStateReceived,
		"in-flight-applying": domain.AssignmentStateApplying,
		"in-flight-applied":  domain.AssignmentStateApplied,
		"halted":             domain.AssignmentStateDriftReconcileHalted,
	})
	_ = inflight
	aRestored.State = domain.AssignmentStateApplying
	_ = assignStore.Upsert(context.Background(), aRestored)
	liveCopy := agents.agents[agentID]
	liveCopy.EffectiveConfigHashHex = strings.Repeat("d", 64)
	agents.agents[agentID] = liveCopy
	beforeSweepCnt := disp.assignCnt
	if count, sErr := driftUC.RunPeriodicSweep(context.Background()); sErr != nil || count != 0 || disp.assignCnt != beforeSweepCnt {
		t.Fatalf("periodic sweep must skip APPLYING in-flight state, count=%d err=%v", count, sErr)
	}

	// Restore EFFECTIVE with divergent hash -> sweep triggers drift heal; 3 rejections trip circuit-breaker.
	aRestored.State = domain.AssignmentStateEffective
	_ = assignStore.Upsert(context.Background(), aRestored)
	disp.assignErr = errors.New("collector rejected")
	fakeNow := time.Date(2026, 12, 9, 2, 0, 0, 0, time.UTC)
	driftUC.Now = func() time.Time { return fakeNow }
	driftUC.RetryBackoff = 5 * time.Second
	for i := 0; i < 3; i++ {
		_, _ = driftUC.RunPeriodicSweep(context.Background())
		nowAssign, _ := assignStore.GetByAgentID(context.Background(), agentID)
		if i < 2 && nowAssign.State != domain.AssignmentStateFailed {
			t.Fatalf("expected FAILED during retry #%d, got %+v", i+1, nowAssign)
		}
		if i == 2 && nowAssign.State != domain.AssignmentStateDriftReconcileHalted {
			t.Fatalf("expected DRIFT_RECONCILE_HALTED after 3 rejections, got %+v", nowAssign)
		}
		fakeNow = fakeNow.Add(10 * time.Second)
	}
	// Further sweeps skip DRIFT_RECONCILE_HALTED completely.
	cntAtHalt := disp.assignCnt
	_, _ = driftUC.RunPeriodicSweep(context.Background())
	if disp.assignCnt != cntAtHalt {
		t.Fatalf("expected halted assignment skipped on sweep, before=%d after=%d", cntAtHalt, disp.assignCnt)
	}
}

func TestSameHashLiveReassignAndWipedStateDriftDetection(t *testing.T) {
	agentID := "99999999-9999-4999-8999-999999999999"
	rev1 := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa1"
	hash1 := strings.Repeat("1", 64)
	effHash1 := strings.Repeat("e", 64)

	revs := fakeRevisions{items: map[string]port.RevisionSnapshot{
		rev1: {RevisionID: rev1, SHA256: hash1, RawYAML: "service:\n"},
	}}
	assignStore := &fakeStore{byAgent: map[string]domain.Assignment{
		agentID: {
			AgentID:           agentID,
			EnrollmentID:      "enroll-1",
			ManagedBy:         domain.ManagedByPolicy,
			OwnerID:           "pol-a",
			DesiredRevisionID: rev1,
			DesiredHash:       hash1,
			ReportedHash:      hash1,
			EffectiveHash:     effHash1,
			State:             domain.AssignmentStateConflict,
			LastError:         "conflicting policies",
		},
	}}
	delivery := &fakeDelivery{compat: port.CompatibilityCheck{
		EnrollmentID:           "enroll-1",
		Live:                   true,
		OS:                     "linux",
		Compatible:             true,
		LiveReportedHashHex:    hash1,
		LiveEffectiveHashHex:   effHash1,
		LiveRemoteConfigStatus: "APPLIED",
		LiveHealthy:            true,
	}}
	uc := AgentReconcilerUseCase{Revisions: revs, Delivery: delivery, Store: assignStore}

	// Same-hash live re-assign (CONFLICT -> MANUAL) converges immediately without pushing duplicate OpAMP config.
	assigned, err := uc.Assign(context.Background(), port.AssignCommand{
		AgentID:    agentID,
		RevisionID: rev1,
		ManagedBy:  domain.ManagedByManual,
		OwnerID:    "admin-lock",
		ActorID:    "admin-lock",
	})
	if err != nil {
		t.Fatalf("Assign failed: %v", err)
	}
	if assigned.State != domain.AssignmentStateEffective || assigned.ManagedBy != domain.ManagedByManual || assigned.EffectiveHash != effHash1 || delivery.pushedCount != 0 {
		t.Fatalf("expected immediate MANUAL/EFFECTIVE without OpAMP re-push, got assigned=%+v pushedCount=%d", assigned, delivery.pushedCount)
	}

	// Wiped-stateDir live session (ComponentsComplete=true, empty live hashes) triggers drift heal in RunPeriodicSweep.
	_ = assignStore.Upsert(context.Background(), domain.Assignment{
		AgentID:           agentID,
		EnrollmentID:      "enroll-2",
		ManagedBy:         domain.ManagedByPolicy,
		OwnerID:           "pol-a",
		DesiredRevisionID: rev1,
		DesiredHash:       hash1,
		ReportedHash:      hash1,
		EffectiveHash:     effHash1,
		State:             domain.AssignmentStateEffective,
	})
	delivery.compat.EnrollmentID = "enroll-2"
	delivery.compat.LiveReportedHashHex = ""
	delivery.compat.LiveEffectiveHashHex = ""
	delivery.compat.LiveRemoteConfigStatus = ""
	disp := &stubPolicyDispatcher{store: assignStore, uc: uc}
	agents := &memAgentDir{agents: map[string]port.LiveAgent{
		agentID: {AgentID: agentID, EnrollmentID: "enroll-2", OS: "linux", Env: "prod", ComponentsComplete: true},
	}}
	driftUC := DriftReconcilerUseCase{
		Store:      assignStore,
		Agents:     agents,
		Reconciler: disp,
	}
	healed, sErr := driftUC.RunPeriodicSweep(context.Background())
	if sErr != nil || healed != 1 || delivery.pushedCount != 1 {
		t.Fatalf("expected wiped-stateDir drift heal (healed=1 pushed=1), got healed=%d pushed=%d err=%v", healed, delivery.pushedCount, sErr)
	}
}

type syncCASAssignmentStore struct {
	mu      sync.Mutex
	byAgent map[string]domain.Assignment
}

func (s *syncCASAssignmentStore) GetByAgentID(_ context.Context, agentID string) (domain.Assignment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.byAgent[agentID]
	if !ok {
		return domain.Assignment{}, domain.ErrAssignmentNotFound
	}
	return a, nil
}

func (s *syncCASAssignmentStore) Upsert(_ context.Context, a domain.Assignment) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	existing, exists := s.byAgent[a.AgentID]
	if exists && existing.Version != a.Version {
		return domain.ErrAssignmentVersionConflict
	}
	a.Version = existing.Version + 1
	s.byAgent[a.AgentID] = a
	return nil
}

func (s *syncCASAssignmentStore) ListPolicyManaged(context.Context) ([]domain.Assignment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]domain.Assignment, 0, len(s.byAgent))
	for _, a := range s.byAgent {
		if a.ManagedBy == domain.ManagedByPolicy {
			out = append(out, a)
		}
	}
	return out, nil
}

type serializedTestDispatcher struct {
	mu sync.Mutex
	uc AgentReconcilerUseCase
}

func (d *serializedTestDispatcher) Assign(ctx context.Context, cmd port.AssignCommand) (domain.Assignment, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.uc.Assign(ctx, cmd)
}

func (d *serializedTestDispatcher) Rollback(ctx context.Context, cmd port.RollbackCommand) (domain.Assignment, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.uc.Rollback(ctx, cmd)
}

func (d *serializedTestDispatcher) ReleaseManual(ctx context.Context, cmd port.ReleaseManualCommand) (domain.Assignment, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.uc.ReleaseManual(ctx, cmd)
}

func (d *serializedTestDispatcher) MarkConflict(ctx context.Context, cmd port.MarkConflictCommand) (domain.Assignment, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.uc.MarkConflict(ctx, cmd)
}

func (d *serializedTestDispatcher) RecordDriftFailure(ctx context.Context, cmd port.RecordDriftFailureCommand) (domain.Assignment, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.uc.RecordDriftFailure(ctx, cmd)
}

func (d *serializedTestDispatcher) ResetDriftFailures(ctx context.Context, cmd port.ResetDriftFailuresCommand) (domain.Assignment, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.uc.ResetDriftFailures(ctx, cmd)
}

func (d *serializedTestDispatcher) GetAssignment(ctx context.Context, id string) (domain.Assignment, error) {
	return d.uc.GetAssignment(ctx, id)
}

func (d *serializedTestDispatcher) NotifyStatus(ctx context.Context, n port.StatusNotification) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, _, err := d.uc.OnAgentStatus(ctx, n)
	return err
}

func (d *serializedTestDispatcher) NotifyAgentConnected(ctx context.Context, n port.AgentConnectedNotification) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := d.uc.OnAgentConnected(ctx, n)
	return err
}

type syncFakeDelivery struct {
	mu      sync.Mutex
	compat  port.CompatibilityCheck
	pushErr error
}

func (d *syncFakeDelivery) CheckLiveCompatibility(context.Context, string, []port.RevisionComponent) (port.CompatibilityCheck, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.compat, nil
}

func (d *syncFakeDelivery) PushRemoteConfig(context.Context, string, string, []byte, []byte) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.pushErr
}

func TestConcurrentDriftAndResetCannotOverwriteManualOwnership(t *testing.T) {
	agentID := "77777777-7777-4777-8777-777777777777"
	rev1 := "cccccccc-cccc-4ccc-8ccc-ccccccccccc1"
	rev2 := "cccccccc-cccc-4ccc-8ccc-ccccccccccc2"
	hash1 := strings.Repeat("c", 64)
	hash2 := strings.Repeat("d", 64)
	policyID := "dddddddd-dddd-4ddd-8ddd-dddddddddddd"

	revs := fakeRevisions{items: map[string]port.RevisionSnapshot{
		rev1: {RevisionID: rev1, SHA256: hash1, RawYAML: "service:\n"},
		rev2: {RevisionID: rev2, SHA256: hash2, RawYAML: "service:\n"},
	}}
	store := &syncCASAssignmentStore{byAgent: map[string]domain.Assignment{}}
	initialPolicy := domain.Assignment{
		AgentID:           agentID,
		EnrollmentID:      "enroll-race",
		ManagedBy:         domain.ManagedByPolicy,
		OwnerID:           policyID,
		DesiredRevisionID: rev1,
		DesiredHash:       hash1,
		EffectiveHash:     hash1,
		State:             domain.AssignmentStateEffective,
		DriftFailures:     2,
		UpdatedBy:         "policy-engine",
		UpdatedAt:         time.Now().UTC(),
	}
	if err := store.Upsert(context.Background(), initialPolicy); err != nil {
		t.Fatalf("seed policy assignment failed: %v", err)
	}

	delivery := &syncFakeDelivery{
		compat: port.CompatibilityCheck{EnrollmentID: "enroll-race", Live: true, OS: "linux", Compatible: true},
	}
	uc := AgentReconcilerUseCase{Revisions: revs, Delivery: delivery, Store: store, MaxConsecutiveDriftFailures: 3}
	disp := &serializedTestDispatcher{uc: uc}

	driftUC := DriftReconcilerUseCase{
		Store:                  store,
		Reconciler:             disp,
		MaxConsecutiveFailures: 3,
	}
	policyUC := PolicyUseCase{
		Store:      store,
		Reconciler: disp,
	}

	// Capture stale POLICY snapshot before a concurrent MANUAL assign takes over.
	stalePolicySnapshot, err := store.GetByAgentID(context.Background(), agentID)
	if err != nil {
		t.Fatalf("GetByAgentID failed: %v", err)
	}

	// Assign MANUAL ownership, then race reconcileDrifted (both circuit-breaker & delivery failure)
	// and resetHaltedForPolicy against MANUAL ownership.
	if _, err := disp.Assign(context.Background(), port.AssignCommand{
		AgentID:    agentID,
		RevisionID: rev2,
		ManagedBy:  domain.ManagedByManual,
		OwnerID:    "operator-manual",
		ActorID:    "operator-manual",
	}); err != nil {
		t.Fatalf("MANUAL Assign failed: %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(3)
		go func() {
			defer wg.Done()
			staleHalted := stalePolicySnapshot
			staleHalted.DriftFailures = 3
			_, _ = driftUC.reconcileDrifted(context.Background(), staleHalted, "race-circuit-breaker")
		}()
		go func() {
			defer wg.Done()
			_, _ = driftUC.reconcileDrifted(context.Background(), stalePolicySnapshot, "race-drift")
		}()
		go func() {
			defer wg.Done()
			_ = policyUC.resetHaltedForPolicy(context.Background(), policyID)
		}()
	}
	wg.Wait()

	final, err := store.GetByAgentID(context.Background(), agentID)
	if err != nil {
		t.Fatalf("final GetByAgentID failed: %v", err)
	}
	if final.ManagedBy != domain.ManagedByManual || final.OwnerID != "operator-manual" || final.DesiredRevisionID != rev2 {
		t.Fatalf("MANUAL ownership was overwritten by concurrent drift/reset: %+v", final)
	}
}
