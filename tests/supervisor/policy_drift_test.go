//go:build supervisor

package supervisor_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	identityport "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	rolloutport "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	rolloutusecase "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/usecase"
	rolloutdomain "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
	rolloutadapters "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/infrastructure/adapters"
	rolloutrestate "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/infrastructure/restateclient"
)

type memSupervisorPolicyStore struct {
	mu   sync.Mutex
	byID map[string]rolloutdomain.Policy
}

func newMemSupervisorPolicyStore() *memSupervisorPolicyStore {
	return &memSupervisorPolicyStore{byID: make(map[string]rolloutdomain.Policy)}
}

func (s *memSupervisorPolicyStore) Create(_ context.Context, p rolloutdomain.Policy) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, existing := range s.byID {
		if existing.Name == p.Name {
			return rolloutdomain.ErrPolicyNameConflict
		}
	}
	s.byID[p.PolicyID] = p.Clone()
	return nil
}

func (s *memSupervisorPolicyStore) GetByID(_ context.Context, id string) (rolloutdomain.Policy, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.byID[id]
	if !ok {
		return rolloutdomain.Policy{}, rolloutdomain.ErrPolicyNotFound
	}
	return p.Clone(), nil
}

func (s *memSupervisorPolicyStore) List(_ context.Context, q rolloutport.PolicyListQuery) (rolloutport.PolicyPage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var items []rolloutdomain.Policy
	for _, p := range s.byID {
		if q.HasEnabled && p.Enabled != q.Enabled {
			continue
		}
		items = append(items, p.Clone())
	}
	return rolloutport.PolicyPage{Items: items}, nil
}

func (s *memSupervisorPolicyStore) ListEnabled(context.Context) ([]rolloutdomain.Policy, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []rolloutdomain.Policy
	for _, p := range s.byID {
		if p.Enabled {
			out = append(out, p.Clone())
		}
	}
	return out, nil
}

func (s *memSupervisorPolicyStore) Update(_ context.Context, p rolloutdomain.Policy) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.byID[p.PolicyID]; !ok {
		return rolloutdomain.ErrPolicyNotFound
	}
	s.byID[p.PolicyID] = p.Clone()
	return nil
}

func (s *memSupervisorPolicyStore) Delete(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.byID[id]; !ok {
		return rolloutdomain.ErrPolicyNotFound
	}
	delete(s.byID, id)
	return nil
}

type connObserverFunc func(context.Context, identityport.AgentConnectedEvent)

func (f connObserverFunc) OnAgentConnected(ctx context.Context, ev identityport.AgentConnectedEvent) {
	f(ctx, ev)
}

// TestPolicyConflictManualOverrideAndDriftCircuitBreakerE2E exercises G07-P01 + G07-P02
// end-to-end against real Supervisor v0.165.0 and ar-imms-otelcol.
func TestPolicyConflictManualOverrideAndDriftCircuitBreakerE2E(t *testing.T) {
	collector := os.Getenv("FLEET_TEST_OTELCOL_BIN")
	if collector == "" {
		collector = os.Getenv("FLEET_CUSTOM_COLLECTOR_BIN")
	}
	if collector == "" {
		t.Skip("FLEET_TEST_OTELCOL_BIN or FLEET_CUSTOM_COLLECTOR_BIN is required")
	}
	t.Setenv("FLEET_TEST_COLLECTOR_BIN", collector)

	h := newHarness(t)
	h.reportComponents = true
	h.nonIdentifyingAttrs = map[string]string{
		"deployment.environment": "prod",
		"host.tag.tier":          "edge",
	}
	srv, _ := h.server(t, nil)

	rev1 := "cccccccc-cccc-4ccc-8ccc-ccccccccccc1"
	rev2 := "cccccccc-cccc-4ccc-8ccc-ccccccccccc2"
	cfg1 := fmt.Sprintf("receivers:\n  nop:\nexporters:\n  nop/one:\nservice:\n  telemetry:\n    metrics:\n      level: none\n  pipelines:\n    metrics:\n      receivers: [nop]\n      exporters: [nop/one]\n")
	cfg2 := fmt.Sprintf("receivers:\n  nop:\nexporters:\n  nop/two:\nservice:\n  telemetry:\n    metrics:\n      level: none\n  pipelines:\n    metrics:\n      receivers: [nop]\n      exporters: [nop/two]\n")

	revs := &memRevisionReader{items: map[string]rolloutport.RevisionSnapshot{}}
	revs.Put(rev1, cfg1, []rolloutport.RevisionComponent{{Kind: "receiver", Type: "nop"}, {Kind: "exporter", Type: "nop"}})
	revs.Put(rev2, cfg2, []rolloutport.RevisionComponent{{Kind: "receiver", Type: "nop"}, {Kind: "exporter", Type: "nop"}})

	assignStore := &memAssignmentStore{byAgent: map[string]rolloutdomain.Assignment{}}
	reconcilerUC := rolloutusecase.AgentReconcilerUseCase{
		Revisions:                   revs,
		Delivery:                    rolloutadapters.IdentityAgentDelivery{Registry: h.registry},
		Store:                       assignStore,
		MaxConsecutiveDriftFailures: 3,
	}
	dispatcher, err := rolloutrestate.NewDirectDispatcher(reconcilerUC)
	if err != nil {
		t.Fatal(err)
	}
	policyStore := newMemSupervisorPolicyStore()
	agentDir := rolloutadapters.IdentityAgentDirectory{Registry: h.registry}
	policyUC := rolloutusecase.PolicyUseCase{
		Policies:   policyStore,
		Revisions:  revs,
		Agents:     agentDir,
		Store:      assignStore,
		Reconciler: dispatcher,
	}
	driftUC := rolloutusecase.DriftReconcilerUseCase{
		Store:                  assignStore,
		Agents:                 agentDir,
		Reconciler:             dispatcher,
		Policies:               policyUC,
		MaxConsecutiveFailures: 3,
		RetryBackoff:           0,
	}

	h.registry.SetRemoteConfigObserver(observerFunc(func(_ context.Context, report identityport.RemoteConfigReport) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		n := rolloutport.StatusNotification{
			AgentID:  report.AgentID.String(),
			Sequence: report.Sequence,
			Report: rolloutdomain.StatusReport{
				EnrollmentID:           report.EnrollmentID,
				HasRemoteConfigStatus:  report.HasRemoteConfigStatus,
				ReportedHashHex:        report.ReportedHashHex,
				Status:                 report.Status,
				ErrorMessage:           report.ErrorMessage,
				EffectiveConfigPresent: report.EffectiveConfigPresent,
				EffectiveConfigHashHex: report.EffectiveConfigHashHex,
				CurrentHealthy:         report.CurrentHealthy,
				ReportedAt:             report.ReportedAt,
			},
		}
		_ = dispatcher.NotifyStatus(ctx, n)
		_, _ = driftUC.OnStatusObserved(ctx, n)
	}))
	h.registry.SetAgentConnectedObserver(connObserverFunc(func(_ context.Context, ev identityport.AgentConnectedEvent) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = dispatcher.NotifyAgentConnected(ctx, rolloutport.AgentConnectedNotification{
			AgentID:            ev.AgentID.String(),
			EnrollmentID:       ev.EnrollmentID,
			Sequence:           ev.Sequence,
			ComponentsComplete: ev.ComponentsComplete,
			ConnectedAt:        ev.ConnectedAt,
		})
		_ = driftUC.OnAgentConnected(ctx, ev.AgentID.String())
	}))

	// 1. Create Policy A BEFORE Agent connects -> connecting Agent with env=prod auto-converges to POLICY/EFFECTIVE rev1.
	polA, err := policyUC.Create(context.Background(), rolloutusecase.CreatePolicyRequest{
		Name:              "prod-edge-rev1",
		Selector:          map[string]string{"os": "linux", "env": "prod", "tier": "edge"},
		DesiredRevisionID: rev1,
		Enabled:           true,
		ActorID:           "policy-e2e",
	})
	if err != nil {
		t.Fatalf("Create Policy A: %v", err)
	}

	proc1 := h.start(t, h.endpoint(srv), filepath.Join(h.root, "policy-state-1"))
	waitAssignmentState(t, assignStore, testAgentID, rolloutdomain.AssignmentStateEffective, 25*time.Second)
	a1, _ := assignStore.GetByAgentID(context.Background(), testAgentID)
	if a1.ManagedBy != rolloutdomain.ManagedByPolicy || a1.DesiredRevisionID != rev1 {
		t.Fatalf("expected POLICY/EFFECTIVE rev1 on connect, got %+v", a1)
	}
	effHash1 := a1.EffectiveHash

	// 2. Create Policy B matching same Agent with rev2 -> CONFLICT fail-safe; Collector stays on effHash1!
	polB, err := policyUC.Create(context.Background(), rolloutusecase.CreatePolicyRequest{
		Name:              "prod-conflict-rev2",
		Selector:          map[string]string{"env": "prod"},
		DesiredRevisionID: rev2,
		Enabled:           true,
		ActorID:           "policy-e2e",
	})
	if err != nil || len(polB.ConflictAgents) != 1 || polB.ConflictAgents[0] != testAgentID {
		t.Fatalf("expected CONFLICT on Policy B creation, got %+v err=%v", polB, err)
	}
	aConflict, _ := assignStore.GetByAgentID(context.Background(), testAgentID)
	if aConflict.State != rolloutdomain.AssignmentStateConflict || aConflict.EffectiveHash != effHash1 {
		t.Fatalf("expected CONFLICT preserving effHash1, got %+v", aConflict)
	}
	if err := policyUC.Delete(context.Background(), polB.Policy.PolicyID, "policy-e2e"); err != nil {
		t.Fatal(err)
	}

	// 3. MANUAL lock -> update Policy A to rev2 must NOT overwrite MANUAL; ReleaseManual + reconcile moves to rev2.
	if _, err := dispatcher.Assign(context.Background(), rolloutport.AssignCommand{
		AgentID:    testAgentID,
		RevisionID: rev1,
		ManagedBy:  rolloutdomain.ManagedByManual,
		OwnerID:    "admin-lock",
		ActorID:    "admin-lock",
	}); err != nil {
		t.Fatal(err)
	}
	waitAssignmentState(t, assignStore, testAgentID, rolloutdomain.AssignmentStateEffective, 20*time.Second)

	updA, err := policyUC.Update(context.Background(), rolloutusecase.UpdatePolicyRequest{
		PolicyID:          polA.Policy.PolicyID,
		DesiredRevisionID: rev2,
		ActorID:           "policy-e2e",
	})
	if err != nil || len(updA.OverriddenManualAgents) != 1 || updA.OverriddenManualAgents[0] != testAgentID {
		t.Fatalf("expected OverriddenManualAgents=[%s], got %+v err=%v", testAgentID, updA, err)
	}
	stillManual, _ := assignStore.GetByAgentID(context.Background(), testAgentID)
	if stillManual.ManagedBy != rolloutdomain.ManagedByManual || stillManual.DesiredRevisionID != rev1 {
		t.Fatalf("MANUAL assignment was overwritten by Policy update: %+v", stillManual)
	}

	if _, err := dispatcher.ReleaseManual(context.Background(), rolloutport.ReleaseManualCommand{
		AgentID: testAgentID,
		ActorID: "admin-lock",
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok, rErr := policyUC.ReconcileAgentByID(context.Background(), testAgentID, "admin-lock"); rErr != nil || !ok {
		t.Fatalf("expected Policy reconciliation after ReleaseManual, ok=%v err=%v", ok, rErr)
	}
	waitAssignmentState(t, assignStore, testAgentID, rolloutdomain.AssignmentStateEffective, 25*time.Second)
	afterRelease, _ := assignStore.GetByAgentID(context.Background(), testAgentID)
	if afterRelease.ManagedBy != rolloutdomain.ManagedByPolicy || afterRelease.DesiredRevisionID != rev2 {
		t.Fatalf("expected POLICY/EFFECTIVE on rev2 after ReleaseManual, got %+v", afterRelease)
	}

	// 4. Simulate Drift (G07-P02): restart Supervisor in fresh stateDir losing remote config -> periodic/event drift self-heals back to rev2.
	proc1.stop()
	wipeAt := time.Now().UTC()
	h.start(t, h.endpoint(srv), filepath.Join(h.root, "policy-state-wiped-2"))

	healedDeadline := time.Now().Add(25 * time.Second)
	var healed bool
	for time.Now().Before(healedDeadline) {
		_, _ = driftUC.RunPeriodicSweep(context.Background())
		curr, gErr := assignStore.GetByAgentID(context.Background(), testAgentID)
		if gErr == nil && curr.State == rolloutdomain.AssignmentStateEffective && curr.DesiredRevisionID == rev2 && curr.ReportedHash == curr.DesiredHash && curr.UpdatedAt.After(wipeAt) {
			healed = true
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	if !healed {
		curr, _ := assignStore.GetByAgentID(context.Background(), testAgentID)
		t.Fatalf("expected self-healed POLICY/EFFECTIVE on rev2 after drift, got %+v", curr)
	}

	// 5. Circuit-Breaker: 3 consecutive Collector rejections -> DRIFT_RECONCILE_HALTED stops infinite retries.
	revs.Put(rev2, "invalid_yaml_key:\n  bad: true\n", nil)
	for i := 0; i < 3; i++ {
		if _, _, fErr := reconcilerUC.OnAgentStatus(context.Background(), rolloutport.StatusNotification{
			AgentID:  testAgentID,
			Sequence: uint64(900 + i),
			Report: rolloutdomain.StatusReport{
				HasRemoteConfigStatus: true,
				ReportedHashHex:       afterRelease.DesiredHash,
				Status:                "FAILED",
				ErrorMessage:          fmt.Sprintf("simulated collector rejection #%d", i+1),
				ReportedAt:            time.Now().UTC(),
			},
		}); fErr != nil {
			t.Fatal(fErr)
		}
	}
	halted, _ := assignStore.GetByAgentID(context.Background(), testAgentID)
	if halted.State != rolloutdomain.AssignmentStateDriftReconcileHalted || halted.DriftFailures != 3 {
		t.Fatalf("expected DRIFT_RECONCILE_HALTED with DriftFailures=3, got %+v", halted)
	}
}
