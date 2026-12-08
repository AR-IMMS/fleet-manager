//go:build supervisor

package supervisor_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	identityport "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	identitydomain "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	rolloutport "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	rolloutusecase "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/usecase"
	rolloutdomain "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
	rolloutadapters "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/infrastructure/adapters"
	rolloutrestate "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/infrastructure/restateclient"
)

type multiAgentVerifier struct {
	byCred map[string]identitydomain.Principal
}

func (v multiAgentVerifier) Verify(_ context.Context, credential string) (identitydomain.Principal, error) {
	p, ok := v.byCred[credential]
	if !ok {
		return identitydomain.Principal{}, identitydomain.ErrCredentialRejected
	}
	return p, nil
}

type memSupervisorDepStore struct {
	mu     sync.Mutex
	byID   map[string]rolloutdomain.Deployment
	byIdem map[string]string
}

func newMemSupervisorDepStore() *memSupervisorDepStore {
	return &memSupervisorDepStore{byID: map[string]rolloutdomain.Deployment{}, byIdem: map[string]string{}}
}

func (s *memSupervisorDepStore) CreateOrGetByIdempotencyKey(_ context.Context, dep rolloutdomain.Deployment) (rolloutdomain.Deployment, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id, ok := s.byIdem[dep.IdempotencyKey]; ok {
		return s.byID[id].Clone(), true, nil
	}
	s.byID[dep.DeploymentID] = dep.Clone()
	s.byIdem[dep.IdempotencyKey] = dep.DeploymentID
	return dep.Clone(), false, nil
}

func (s *memSupervisorDepStore) GetByID(_ context.Context, id string) (rolloutdomain.Deployment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.byID[id]
	if !ok {
		return rolloutdomain.Deployment{}, rolloutdomain.ErrDeploymentNotFound
	}
	return d.Clone(), nil
}

func (s *memSupervisorDepStore) List(context.Context, rolloutport.DeploymentListQuery) (rolloutport.DeploymentPage, error) {
	return rolloutport.DeploymentPage{}, nil
}

func (s *memSupervisorDepStore) UpdateTarget(_ context.Context, depID, agentID string, update rolloutport.DeploymentTargetUpdate) (rolloutdomain.Deployment, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.byID[depID]
	if !ok {
		return rolloutdomain.Deployment{}, false, rolloutdomain.ErrDeploymentNotFound
	}
	if update.OnlyIfRevisionHash != "" && d.RevisionHash != update.OnlyIfRevisionHash {
		return d.Clone(), false, nil
	}
	for i := range d.Targets {
		if d.Targets[i].AgentID == agentID {
			if update.OnlyIfCurrentState != "" && d.Targets[i].State != update.OnlyIfCurrentState {
				return d.Clone(), false, nil
			}
			d.Targets[i].State = update.State
			if update.ManagedBy != "" {
				d.Targets[i].ManagedBy = update.ManagedBy
			}
			d.Targets[i].SkipReason = update.SkipReason
			if update.PreviousRevisionID != "" {
				d.Targets[i].PreviousRevisionID = update.PreviousRevisionID
			}
			d.Targets[i].LastError = update.LastError
			d.Targets[i].UpdatedAt = update.UpdatedAt
			d.Summary, d.Status = rolloutdomain.ComputeDeploymentSummary(d.Targets)
			d.UpdatedAt = update.UpdatedAt
			s.byID[depID] = d
			return d.Clone(), true, nil
		}
	}
	return rolloutdomain.Deployment{}, false, rolloutdomain.ErrDeploymentTargetNotFound
}

func (s *memSupervisorDepStore) FindPendingOfflineByAgentID(_ context.Context, agentID string) ([]rolloutdomain.Deployment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []rolloutdomain.Deployment
	for _, d := range s.byID {
		for _, tgt := range d.Targets {
			if tgt.AgentID == agentID && tgt.State == rolloutdomain.TargetStatePendingOffline {
				out = append(out, d.Clone())
				break
			}
		}
	}
	return out, nil
}

type connectedObserverFunc func(context.Context, identityport.AgentConnectedEvent)

func (f connectedObserverFunc) OnAgentConnected(ctx context.Context, ev identityport.AgentConnectedEvent) {
	f(ctx, ev)
}

// TestBulkDeploymentOfflineReconnectAndRollback exercises G04-P01 + G04-P02 end-to-end
// across 3 official OpAMP Supervisors v0.165.0 + real ar-imms-otelcol binary:
// Agent A = MANUAL lock (SKIPPED), Agent B = online (EFFECTIVE -> Rollback), Agent C = offline -> reconnect (<5s -> EFFECTIVE).
func TestBulkDeploymentOfflineReconnectAndRollback(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("bulk deployment multi-supervisor E2E runs on Linux")
	}
	collector := os.Getenv("FLEET_CUSTOM_COLLECTOR_BIN")
	if collector == "" {
		t.Skip("FLEET_CUSTOM_COLLECTOR_BIN not set")
	}
	t.Setenv("FLEET_TEST_COLLECTOR_BIN", collector)

	agentAID := "10000000-0000-4000-8000-000000000001"
	agentBID := "20000000-0000-4000-8000-000000000002"
	agentCID := "30000000-0000-4000-8000-000000000003"
	credA, credB, credC := "token-agent-a-0123456789abcdef", "token-agent-b-0123456789abcdef", "token-agent-c-0123456789abcdef"
	enrA, enrB, enrC := "enroll-a", "enroll-b", "enroll-c"

	pA, _ := identitydomain.NewPrincipal(agentAID, enrA, "cred-a")
	pB, _ := identitydomain.NewPrincipal(agentBID, enrB, "cred-b")
	pC, _ := identitydomain.NewPrincipal(agentCID, enrC, "cred-c")

	h := newHarness(t)
	h.reportComponents = true
	srv, _ := h.serverWithVerifier(t, multiAgentVerifier{
		byCred: map[string]identitydomain.Principal{credA: pA, credB: pB, credC: pC},
	}, nil)

	revs := &memRevisionReader{items: map[string]rolloutport.RevisionSnapshot{}}
	assignStore := &memAssignmentStore{byAgent: map[string]rolloutdomain.Assignment{}}
	depStore := newMemSupervisorDepStore()

	reconcilerUC := rolloutusecase.AgentReconcilerUseCase{
		Revisions:   revs,
		Delivery:    rolloutadapters.IdentityAgentDelivery{Registry: h.registry},
		Store:       assignStore,
		Deployments: depStore,
	}
	dispatcher, err := rolloutrestate.NewDirectDispatcher(reconcilerUC)
	if err != nil {
		t.Fatal(err)
	}
	runner, err := rolloutrestate.NewDirectDeploymentDispatcher(dispatcher, depStore)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = runner.Stop(stopCtx)
	})

	h.registry.SetRemoteConfigObserver(observerFunc(func(_ context.Context, report identityport.RemoteConfigReport) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = dispatcher.NotifyStatus(ctx, rolloutport.StatusNotification{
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
		})
	}))
	h.registry.SetAgentConnectedObserver(connectedObserverFunc(func(_ context.Context, ev identityport.AgentConnectedEvent) {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = dispatcher.NotifyAgentConnected(ctx, rolloutport.AgentConnectedNotification{
				AgentID:            ev.AgentID.String(),
				EnrollmentID:       ev.EnrollmentID,
				Sequence:           ev.Sequence,
				ComponentsComplete: ev.ComponentsComplete,
				ConnectedAt:        ev.ConnectedAt,
			})
		}()
	}))

	// Start Supervisors A and B; leave Supervisor C offline.
	h.startWithCredential(t, h.endpoint(srv), filepath.Join(h.root, "state-a"), credA)
	h.startWithCredential(t, h.endpoint(srv), filepath.Join(h.root, "state-b"), credB)

	reqComps := []identitydomain.ComponentRef{
		{Kind: "receiver", Type: "nop"},
		{Kind: "exporter", Type: "nop"},
	}
	waitAgentCompatible(t, h, pA.AgentID(), enrA, reqComps)
	waitAgentCompatible(t, h, pB.AgentID(), enrB, reqComps)

	rev0ID := "00000000-0000-4000-8000-000000000010"
	rev1ID := "00000000-0000-4000-8000-000000000011"
	rev0YAML := "receivers:\n  nop: {}\nexporters:\n  nop: {}\nservice:\n  telemetry:\n    metrics:\n      level: none\n  pipelines:\n    metrics:\n      receivers: [nop]\n      exporters: [nop]\n"
	rev1YAML := "receivers:\n  nop: {}\nexporters:\n  debug: {}\nservice:\n  telemetry:\n    metrics:\n      level: none\n  pipelines:\n    metrics:\n      receivers: [nop]\n      exporters: [debug]\n"

	revs.Put(rev0ID, rev0YAML, []rolloutport.RevisionComponent{{Kind: "receiver", Type: "nop"}, {Kind: "exporter", Type: "nop"}})
	revs.Put(rev1ID, rev1YAML, []rolloutport.RevisionComponent{{Kind: "receiver", Type: "nop"}, {Kind: "exporter", Type: "debug"}})

	// Agent A gets MANUAL rev0 lock; Agent B gets rev0 then releases MANUAL lock so Deployment records previous_revision_id=rev0.
	if _, err := dispatcher.Assign(context.Background(), rolloutport.AssignCommand{
		AgentID: agentAID, RevisionID: rev0ID, ManagedBy: rolloutdomain.ManagedByManual, ActorID: "admin-a",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := dispatcher.Assign(context.Background(), rolloutport.AssignCommand{
		AgentID: agentBID, RevisionID: rev0ID, ManagedBy: rolloutdomain.ManagedByManual, ActorID: "admin-b",
	}); err != nil {
		t.Fatal(err)
	}
	waitAssignmentState(t, assignStore, agentAID, rolloutdomain.AssignmentStateEffective, 25*time.Second)
	waitAssignmentState(t, assignStore, agentBID, rolloutdomain.AssignmentStateEffective, 25*time.Second)
	if _, err := dispatcher.ReleaseManual(context.Background(), rolloutport.ReleaseManualCommand{AgentID: agentBID, ActorID: "admin-b"}); err != nil {
		t.Fatal(err)
	}

	depUC := rolloutusecase.DeploymentUseCase{
		Revisions:      revs,
		Deployments:    depStore,
		Reconciler:     dispatcher,
		Runner:         runner,
		MaxConcurrency: 8,
	}

	created, err := depUC.Create(context.Background(), rolloutusecase.CreateDeploymentRequest{
		RevisionID:     rev1ID,
		TargetAgentIDs: []string{agentAID, agentBID, agentCID},
		ForceOverride:  false,
		ActorID:        "release-bot",
		IdempotencyKey: "sup-bulk-1",
	})
	if err != nil {
		t.Fatalf("Create deployment failed: %v", err)
	}
	depID := created.Deployment.DeploymentID

	// Wait for initial fan-out: A=SKIPPED (OWNED_BY_MANUAL), B=EFFECTIVE, C=PENDING_OFFLINE.
	depPhase1 := waitDeploymentCondition(t, depStore, depID, 25*time.Second, func(d rolloutdomain.Deployment) bool {
		return d.Summary.Skipped == 1 && d.Summary.Effective == 1 && d.Summary.PendingOffline == 1
	})
	if tgtA, ok := findTarget(depPhase1, agentAID); !ok || tgtA.SkipReason != rolloutdomain.SkipReasonOwnedByManual {
		t.Fatalf("expected Agent A SKIPPED(OWNED_BY_MANUAL), got %+v", tgtA)
	}

	// Start offline Supervisor C and measure reconnect push (<2s) and full Supervisor+Collector convergence (<10s).
	connectStart := time.Now()
	h.startWithCredential(t, h.endpoint(srv), filepath.Join(h.root, "state-c"), credC)
	waitAgentCompatible(t, h, pC.AgentID(), enrC, reqComps)
	compatibleAt := time.Now()

	_ = waitDeploymentCondition(t, depStore, depID, 5*time.Second, func(d rolloutdomain.Deployment) bool {
		tgtC, ok := findTarget(d, agentCID)
		return ok && (tgtC.State == rolloutdomain.TargetStateInProgress || tgtC.State == rolloutdomain.TargetStateEffective)
	})
	pushElapsed := time.Since(compatibleAt)
	if pushElapsed >= 2*time.Second {
		t.Fatalf("expected reconnect RemoteConfig push <2s, took %s", pushElapsed)
	}

	depCompleted := waitDeploymentCondition(t, depStore, depID, 15*time.Second, func(d rolloutdomain.Deployment) bool {
		return d.Status == rolloutdomain.DeploymentStatusCompleted && d.Summary.Effective == 2 && d.Summary.Skipped == 1
	})
	reconnectElapsed := time.Since(compatibleAt)
	t.Logf("Offline Agent C pushed in %s and converged EFFECTIVE in %s (total from process start: %s)", pushElapsed, reconnectElapsed, time.Since(connectStart))
	if reconnectElapsed >= 10*time.Second {
		t.Fatalf("expected offline reconnect convergence <10s, took %s", reconnectElapsed)
	}
	_ = depCompleted

	// Rollback single target B back to rev0, then confirm second rollback fails ownership check or previous check cleanly.
	rbRes, err := depUC.RollbackTarget(context.Background(), rolloutusecase.RollbackDeploymentTargetRequest{
		DeploymentID:   depID,
		AgentID:        agentBID,
		ActorID:        "release-bot",
		IdempotencyKey: "rb-b-1",
	})
	if err != nil || rbRes.Assignment.DesiredRevisionID != rev0ID {
		t.Fatalf("RollbackTarget B failed: %+v err=%v", rbRes, err)
	}
	restoredB := waitAssignmentState(t, assignStore, agentBID, rolloutdomain.AssignmentStateEffective, 25*time.Second)
	if restoredB.DesiredRevisionID != rev0ID {
		t.Fatalf("expected B restored to rev0, got %+v", restoredB)
	}

	// If Agent B is taken over by MANUAL, Deployment RollbackTarget must reject with ErrDeploymentOwnershipChanged.
	if _, err := dispatcher.Assign(context.Background(), rolloutport.AssignCommand{
		AgentID: agentBID, RevisionID: rev1ID, ManagedBy: rolloutdomain.ManagedByManual, ActorID: "admin-b",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := depUC.RollbackTarget(context.Background(), rolloutusecase.RollbackDeploymentTargetRequest{
		DeploymentID:   depID,
		AgentID:        agentBID,
		ActorID:        "release-bot",
		IdempotencyKey: "rb-b-2",
	}); !errors.Is(err, rolloutdomain.ErrDeploymentOwnershipChanged) {
		t.Fatalf("expected ErrDeploymentOwnershipChanged after MANUAL takeover, got %v", err)
	}
}

func waitAgentCompatible(t *testing.T, h *opampHarness, agentID identitydomain.AgentID, enrollmentID string, required []identitydomain.ComponentRef) {
	t.Helper()
	deadline := time.Now().Add(supervisorStartLimit)
	for time.Now().Before(deadline) {
		if h.registry.CheckCompatibility(agentID, enrollmentID, required, time.Now().UTC()).Compatible {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for agent %s compatibility", agentID.String())
}

func waitDeploymentCondition(t *testing.T, store *memSupervisorDepStore, depID string, timeout time.Duration, pred func(rolloutdomain.Deployment) bool) rolloutdomain.Deployment {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if d, err := store.GetByID(context.Background(), depID); err == nil && pred(d) {
			return d
		}
		time.Sleep(50 * time.Millisecond)
	}
	last, _ := store.GetByID(context.Background(), depID)
	t.Fatalf("timed out waiting for deployment %s condition; last=%+v", depID, last)
	return rolloutdomain.Deployment{}
}

func findTarget(dep rolloutdomain.Deployment, agentID string) (rolloutdomain.DeploymentTarget, bool) {
	for _, tgt := range dep.Targets {
		if tgt.AgentID == agentID {
			return tgt, true
		}
	}
	return rolloutdomain.DeploymentTarget{}, false
}
