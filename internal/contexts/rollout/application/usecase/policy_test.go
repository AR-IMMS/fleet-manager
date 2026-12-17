package usecase

import (
	"context"
	"errors"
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

func TestPolicyEngineManualPrecedenceSpecificityAndDriftSweep(t *testing.T) {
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
			ReportedHash:      hash1,
			EffectiveHash:     effHash1,
			ReportedStatus:    "APPLIED",
			ReportedHealthy:   true,
			State:             domain.AssignmentStateConverged,
		},
	}}
	delivery := &fakeDelivery{compat: port.CompatibilityCheck{EnrollmentID: "enroll-1", Live: true, OS: "linux", Compatible: true}}
	uc := AgentReconcilerUseCase{Revisions: revs, Delivery: delivery, Store: assignStore}
	disp := &stubPolicyDispatcher{store: assignStore, uc: uc}
	agents := &memAgentDir{agents: map[string]port.LiveAgent{
		agentID:       {AgentID: agentID, EnrollmentID: "enroll-1", OS: "linux", Env: "prod", Online: true, ComponentsComplete: true},
		manualAgentID: {AgentID: manualAgentID, EnrollmentID: "enroll-manual", OS: "linux", Env: "prod", Online: true, ComponentsComplete: true},
	}}
	policyStore := newMemPolicyStore()
	policyUC := PolicyUseCase{Policies: policyStore, Revisions: revs, Agents: agents, Store: assignStore, Reconciler: disp}

	// Branch guards (only CustomRemediationScripts remains deferred).
	var be *brancherr.BranchError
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
	if a1.ManagedBy != domain.ManagedByPolicy || a1.State != domain.AssignmentStatePending || a1.DesiredRevisionID != rev1 {
		t.Fatalf("expected POLICY/PENDING rev1, got %+v", a1)
	}
	// MANUAL stays untouched.
	m1, _ := assignStore.GetByAgentID(context.Background(), manualAgentID)
	if m1.ManagedBy != domain.ManagedByManual || m1.DesiredRevisionID != rev1 {
		t.Fatalf("MANUAL assignment was illegally overwritten: %+v", m1)
	}

	// Simulate convergence of agentID to CONVERGED with effHash1.
	a1.ReportedHash = hash1
	a1.EffectiveHash = effHash1
	a1.ReportedStatus = "APPLIED"
	a1.ReportedHealthy = true
	a1.State = a1.DeriveState()
	_ = assignStore.Upsert(context.Background(), a1)

	// Create less-specific Policy B targeting rev2 -> Policy A (2 keys > 1 key) keeps ownership cleanly.
	pushesBeforeB := delivery.pushedCount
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
	if len(resB.MatchedAgents) != 0 || len(resB.OverriddenWarnings) != 1 || resB.OverriddenWarnings[0].AgentID != agentID || resB.OverriddenWarnings[0].WinningPolicyID != resA.Policy.PolicyID {
		t.Fatalf("expected OverriddenWarnings naming Policy A, got %+v", resB)
	}
	if delivery.pushedCount != pushesBeforeB {
		t.Fatalf("overridden Policy B must not push config over OpAMP; before=%d after=%d", pushesBeforeB, delivery.pushedCount)
	}
	aKeep, _ := assignStore.GetByAgentID(context.Background(), agentID)
	if aKeep.OwnerID != resA.Policy.PolicyID || aKeep.DesiredRevisionID != rev1 || aKeep.DeriveState() != domain.AssignmentStateConverged {
		t.Fatalf("expected Policy A retaining CONVERGED rev1, got %+v", aKeep)
	}

	// Deleting Policy A promotes Policy B (rev2); deleting Policy B instead leaves Policy A active for drift sweep.
	_ = policyUC.Delete(context.Background(), resB.Policy.PolicyID, "admin-1")

	driftUC := DriftReconcilerUseCase{
		Store:      assignStore,
		Agents:     agents,
		Reconciler: disp,
		Policies:   policyUC,
	}
	liveCopy := agents.agents[agentID]
	liveCopy.EffectiveConfigHashHex = strings.Repeat("d", 64)
	agents.agents[agentID] = liveCopy
	beforeSweepCnt := disp.assignCnt
	count, sErr := driftUC.RunPeriodicSweep(context.Background())
	if sErr != nil || count != 1 || disp.assignCnt != beforeSweepCnt+1 {
		t.Fatalf("expected periodic sweep to heal drifted assignment, count=%d err=%v", count, sErr)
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
			ReportedStatus:    "FAILED",
			State:             domain.AssignmentStateError,
			LastError:         "previous failure",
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

	// Same-hash live re-assign (ERROR -> MANUAL) converges immediately without pushing duplicate OpAMP config.
	assigned, err := uc.Assign(context.Background(), port.AssignCommand{
		AgentID:       agentID,
		RevisionID:    rev1,
		ManagedBy:     domain.ManagedByManual,
		OwnerID:       "admin-lock",
		ActorID:       "admin-lock",
		ForceOverride: true,
	})
	if err != nil {
		t.Fatalf("Assign failed: %v", err)
	}
	if assigned.DeriveState() != domain.AssignmentStateConverged || assigned.ManagedBy != domain.ManagedByManual || assigned.EffectiveHash != effHash1 || delivery.pushedCount != 0 {
		t.Fatalf("expected immediate MANUAL/CONVERGED without OpAMP re-push, got assigned=%+v pushedCount=%d", assigned, delivery.pushedCount)
	}

	// Wiped-stateDir live session (Online=true, ComponentsComplete=true, empty live hashes) triggers drift heal in RunPeriodicSweep.
	_ = assignStore.Upsert(context.Background(), domain.Assignment{
		AgentID:           agentID,
		EnrollmentID:      "enroll-2",
		ManagedBy:         domain.ManagedByPolicy,
		OwnerID:           "pol-a",
		DesiredRevisionID: rev1,
		DesiredHash:       hash1,
		ReportedHash:      hash1,
		EffectiveHash:     effHash1,
		ReportedStatus:    "APPLIED",
		ReportedHealthy:   true,
		State:             domain.AssignmentStateConverged,
	})
	delivery.compat.EnrollmentID = "enroll-2"
	delivery.compat.LiveReportedHashHex = ""
	delivery.compat.LiveEffectiveHashHex = ""
	delivery.compat.LiveRemoteConfigStatus = ""
	disp := &stubPolicyDispatcher{store: assignStore, uc: uc}
	agents := &memAgentDir{agents: map[string]port.LiveAgent{
		agentID: {AgentID: agentID, EnrollmentID: "enroll-2", OS: "linux", Env: "prod", Online: true, ComponentsComplete: true},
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

func (s *syncCASAssignmentStore) ListPending(context.Context) ([]domain.Assignment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []domain.Assignment
	for _, a := range s.byAgent {
		if a.DeriveState() == domain.AssignmentStatePending {
			out = append(out, a)
		}
	}
	return out, nil
}

func (s *syncCASAssignmentStore) FindByAgentIDs(_ context.Context, agentIDs []string) (map[string]domain.Assignment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]domain.Assignment, len(agentIDs))
	for _, id := range agentIDs {
		if a, ok := s.byAgent[id]; ok {
			out[id] = a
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
		ReportedHash:      hash1,
		EffectiveHash:     hash1,
		ReportedStatus:    "APPLIED",
		ReportedHealthy:   true,
		State:             domain.AssignmentStateConverged,
		UpdatedBy:         "policy-engine",
		UpdatedAt:         time.Now().UTC(),
	}
	if err := store.Upsert(context.Background(), initialPolicy); err != nil {
		t.Fatalf("seed policy assignment failed: %v", err)
	}

	delivery := &syncFakeDelivery{
		compat: port.CompatibilityCheck{EnrollmentID: "enroll-race", Live: true, OS: "linux", Compatible: true},
	}
	uc := AgentReconcilerUseCase{Revisions: revs, Delivery: delivery, Store: store}
	disp := &serializedTestDispatcher{uc: uc}

	driftUC := DriftReconcilerUseCase{
		Store:      store,
		Reconciler: disp,
	}

	// Capture stale POLICY snapshot before a concurrent MANUAL assign takes over.
	stalePolicySnapshot, err := store.GetByAgentID(context.Background(), agentID)
	if err != nil {
		t.Fatalf("GetByAgentID failed: %v", err)
	}

	// Assign MANUAL ownership, then race reconcileDrifted against MANUAL ownership.
	if _, err := disp.Assign(context.Background(), port.AssignCommand{
		AgentID:       agentID,
		RevisionID:    rev2,
		ManagedBy:     domain.ManagedByManual,
		OwnerID:       "operator-manual",
		ActorID:       "operator-manual",
		ForceOverride: true,
	}); err != nil {
		t.Fatalf("MANUAL Assign failed: %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = driftUC.reconcileDrifted(context.Background(), stalePolicySnapshot, "race-drift")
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

func TestPolicyPriorityAndCELSelector(t *testing.T) {
	ctx := context.Background()
	agentID := "99999999-9999-4999-8999-999999999991"
	revBase := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa1"
	revHigh := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa2"
	hashBase := strings.Repeat("1", 64)
	hashHigh := strings.Repeat("2", 64)

	revs := fakeRevisions{items: map[string]port.RevisionSnapshot{
		revBase: {RevisionID: revBase, SHA256: hashBase, RawYAML: "service:\n"},
		revHigh: {RevisionID: revHigh, SHA256: hashHigh, RawYAML: "service:\n"},
	}}
	assignStore := &fakeStore{byAgent: map[string]domain.Assignment{}}
	policyStore := newMemPolicyStore()
	delivery := &fakeDelivery{
		compat: port.CompatibilityCheck{EnrollmentID: "enroll-cel", Live: true, OS: "linux", Compatible: true},
	}
	agents := &memAgentDir{agents: map[string]port.LiveAgent{
		agentID: {
			AgentID:            agentID,
			EnrollmentID:       "enroll-cel",
			OS:                 "linux",
			Arch:               "arm64",
			Env:                "prod",
			Hostname:           "edge-arm-01",
			HostTags:           map[string]string{"tier": "canary", "zone": "ap-1"},
			Online:             true,
			ComponentsComplete: true,
		},
	}}
	uc := AgentReconcilerUseCase{Revisions: revs, Delivery: delivery, Store: assignStore}
	disp := &stubPolicyDispatcher{store: assignStore, uc: uc}
	policyUC := PolicyUseCase{Policies: policyStore, Revisions: revs, Agents: agents, Store: assignStore, Reconciler: disp}

	if _, err := policyUC.Create(ctx, CreatePolicyRequest{
		Name:              "bad-cel",
		DesiredRevisionID: revBase,
		SelectorCEL:       "os == 'linux' &&",
		Enabled:           true,
		ActorID:           "admin-1",
	}); !errors.Is(err, domain.ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for invalid CEL syntax, got %v", err)
	}
	if _, err := policyUC.Create(ctx, CreatePolicyRequest{
		Name:              "nonbool-cel",
		DesiredRevisionID: revBase,
		SelectorCEL:       "os + '-v1'",
		Enabled:           true,
		ActorID:           "admin-1",
	}); !errors.Is(err, domain.ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for non-bool CEL expression, got %v", err)
	}

	// Higher specificity exact-match policy (priority=0).
	baseRes, err := policyUC.Create(ctx, CreatePolicyRequest{
		Name:              "exact-linux-prod",
		Selector:          map[string]string{"os": "linux", "env": "prod", "zone": "ap-1"},
		DesiredRevisionID: revBase,
		Priority:          0,
		Enabled:           true,
		ActorID:           "admin-1",
	})
	if err != nil {
		t.Fatalf("create exact policy: %v", err)
	}

	// Higher priority CEL policy (priority=100) overrides higher-specificity priority=0 policy.
	celRes, err := policyUC.Create(ctx, CreatePolicyRequest{
		Name:              "canary-arm64-cel",
		DesiredRevisionID: revHigh,
		SelectorCEL:       "arch == 'arm64' && tags['tier'] == 'canary' && hostname.startsWith('edge-')",
		Priority:          100,
		Enabled:           true,
		ActorID:           "admin-1",
	})
	if err != nil {
		t.Fatalf("create CEL priority policy: %v", err)
	}
	if celRes.Policy.Priority != 100 || celRes.Policy.SelectorCEL == "" {
		t.Fatalf("unexpected CEL policy fields: %+v", celRes.Policy)
	}

	gotAssign, err := assignStore.GetByAgentID(ctx, agentID)
	if err != nil {
		t.Fatalf("GetByAgentID: %v", err)
	}
	if gotAssign.OwnerID != celRes.Policy.PolicyID || gotAssign.DesiredRevisionID != revHigh {
		t.Fatalf("expected priority=100 CEL policy (%s) to win over %s, got %+v", celRes.Policy.PolicyID, baseRes.Policy.PolicyID, gotAssign)
	}

	// Update CEL policy: switch back to exact selector, clear CEL, lower priority below 0.
	updated, err := policyUC.Update(ctx, UpdatePolicyRequest{
		PolicyID:         celRes.Policy.PolicyID,
		Selector:         map[string]string{"os": "linux"},
		ClearSelectorCEL: true,
		HasPriority:      true,
		Priority:         -10,
		ActorID:          "admin-1",
	})
	if err != nil {
		t.Fatalf("update CEL policy: %v", err)
	}
	if updated.Policy.Priority != -10 || updated.Policy.SelectorCEL != "" {
		t.Fatalf("unexpected updated policy: %+v", updated.Policy)
	}
	gotAssign, err = assignStore.GetByAgentID(ctx, agentID)
	if err != nil {
		t.Fatalf("GetByAgentID after update: %v", err)
	}
	if gotAssign.OwnerID != baseRes.Policy.PolicyID || gotAssign.DesiredRevisionID != revBase {
		t.Fatalf("expected base policy (%s) to reclaim winner after lowering priority, got %+v", baseRes.Policy.PolicyID, gotAssign)
	}
}
