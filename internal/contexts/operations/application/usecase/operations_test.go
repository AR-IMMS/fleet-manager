package usecase

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/domain"
	"github.com/AR-IMMS/fleet-manager/internal/shared/brancherr"
)

type stubCustomClient struct {
	resp []byte
	err  error
}

func (s stubCustomClient) SendCustomMessage(context.Context, string, string, string, string, []byte) ([]byte, error) {
	return s.resp, s.err
}

type stubPreviewExec struct {
	after    []string
	warnings []string
	err      error
}

func (s stubPreviewExec) Execute(context.Context, string, []string, string) ([]string, []string, error) {
	return s.after, s.warnings, s.err
}

func TestCaptureSnapshotUseCaseBoundsAndBranches(t *testing.T) {
	agentID := "11111111-1111-4111-8111-111111111111"
	uc := CaptureSnapshotUseCase{
		Client: stubCustomClient{
			resp: []byte(`{"correlation_id":"x","signal":"traces","items":[{"a":1},{"a":2}],"truncated":false}`),
		},
	}

	var be *brancherr.BranchError
	if _, err := uc.Execute(context.Background(), CaptureSnapshotRequest{AgentID: agentID, ContinuousStream: true, ActorID: "a"}); !errors.As(err, &be) || be.Tag != "BRANCH[G05-P01-ContinuousLiveTapStreaming]" {
		t.Fatalf("expected ContinuousLiveTapStreaming branch, got %v", err)
	}
	if _, err := uc.Execute(context.Background(), CaptureSnapshotRequest{AgentID: agentID, PersistSamples: true, ActorID: "a"}); !errors.As(err, &be) || be.Tag != "BRANCH[G05-P01-PersistentSampleReplay]" {
		t.Fatalf("expected PersistentSampleReplay branch, got %v", err)
	}
	if _, err := uc.Execute(context.Background(), CaptureSnapshotRequest{AgentID: agentID, MaxItems: 21, ActorID: "a"}); !errors.Is(err, domain.ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for max_items > 20, got %v", err)
	}

	res, err := uc.Execute(context.Background(), CaptureSnapshotRequest{AgentID: agentID, Pipeline: "traces", ActorID: "ops-1"})
	if err != nil || len(res.ItemsJSON) != 2 || res.Signal != "traces" {
		t.Fatalf("unexpected capture result: %+v err=%v", res, err)
	}
}

func TestPreviewProcessorUseCaseBoundsAndBranches(t *testing.T) {
	uc := PreviewProcessorUseCase{
		Executor: stubPreviewExec{after: []string{`{"redacted":true}`}},
	}
	var be *brancherr.BranchError
	if _, err := uc.Execute(context.Background(), PreviewProcessorRequest{MultiBatch: true, ActorID: "a"}); !errors.As(err, &be) || be.Tag != "BRANCH[G05-P02-StatefulMultiBatchPreview]" {
		t.Fatalf("expected StatefulMultiBatchPreview branch, got %v", err)
	}
	if _, err := uc.Execute(context.Background(), PreviewProcessorRequest{Signal: "traces", SnapshotItemsJSON: []string{"not-json"}, DraftProcessorYAML: "processors:\n  attributes:\n", ActorID: "a"}); !errors.Is(err, domain.ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest on invalid JSON item, got %v", err)
	}

	res, err := uc.Execute(context.Background(), PreviewProcessorRequest{
		Signal:             "traces",
		SnapshotItemsJSON:  []string{`{"email":"alice@example.com"}`},
		DraftProcessorYAML: "processors:\n  attributes:\n",
		ActorID:            "ops-1",
	})
	if err != nil || len(res.BeforeJSON) != 1 || res.BeforeJSON[0] != `{"email":"alice@example.com"}` || res.AfterJSON[0] != `{"redacted":true}` {
		t.Fatalf("unexpected preview result: %+v err=%v", res, err)
	}
}

type stubControlClient struct {
	live    port.AgentLiveHealth
	hasLive bool
	prev    uint64
	sendErr error
	sent    int
}

func (s *stubControlClient) LiveHealth(string) (port.AgentLiveHealth, bool) {
	return s.live, s.hasLive
}

func (s *stubControlClient) SendRestartCommand(context.Context, string) (uint64, error) {
	s.sent++
	return s.prev, s.sendErr
}

type memRestartStore struct {
	byID   map[string]domain.RestartOperation
	byIdem map[string]domain.RestartOperation
}

func newMemRestartStore() *memRestartStore {
	return &memRestartStore{
		byID:   make(map[string]domain.RestartOperation),
		byIdem: make(map[string]domain.RestartOperation),
	}
}

func (m *memRestartStore) GetByID(_ context.Context, id string) (domain.RestartOperation, error) {
	op, ok := m.byID[id]
	if !ok {
		return domain.RestartOperation{}, domain.ErrOperationNotFound
	}
	return op, nil
}

func (m *memRestartStore) GetByIdempotencyKey(_ context.Context, key string) (domain.RestartOperation, bool, error) {
	op, ok := m.byIdem[key]
	return op, ok, nil
}

func (m *memRestartStore) LatestForAgent(_ context.Context, agentID string) (domain.RestartOperation, bool, error) {
	var latest domain.RestartOperation
	var found bool
	for _, op := range m.byID {
		if op.AgentID == agentID && (!found || op.RequestedAt.After(latest.RequestedAt)) {
			latest = op
			found = true
		}
	}
	return latest, found, nil
}

func (m *memRestartStore) CreatePending(_ context.Context, op domain.RestartOperation) error {
	if _, exists := m.byIdem[op.IdempotencyKey]; exists {
		return domain.ErrIdempotencyConflict
	}
	m.byID[op.OperationID] = op
	m.byIdem[op.IdempotencyKey] = op
	return nil
}

func (m *memRestartStore) UpdateVerification(_ context.Context, op domain.RestartOperation) error {
	if _, exists := m.byID[op.OperationID]; !exists {
		return domain.ErrOperationNotFound
	}
	m.byID[op.OperationID] = op
	m.byIdem[op.IdempotencyKey] = op
	return nil
}

func (m *memRestartStore) FindPendingByAgent(_ context.Context, agentID string) ([]domain.RestartOperation, error) {
	var out []domain.RestartOperation
	for _, op := range m.byID {
		if op.AgentID == agentID && op.Status == domain.RestartStatusPending {
			out = append(out, op)
		}
	}
	return out, nil
}

func TestGetAgentDiagnosticsUseCaseLayer2RedactionAndBranches(t *testing.T) {
	agentID := "11111111-1111-4111-8111-111111111111"
	uc := GetAgentDiagnosticsUseCase{
		Client: stubCustomClient{
			resp: []byte(`{"correlation_id":"d1","overall_healthy":true,"start_time_unix_nano":555,"components_health":[{"component_id":"otlp_http","kind":"exporter","status":"UNHEALTHY","healthy":false,"last_error":"failed Authorization=Bearer secret-xyz"}],"error_logs":["2026-12-09 error api_key=sk_live_abc failed"],"truncated":false,"redacted":true}`),
		},
		Control: &stubControlClient{
			hasLive: true,
			live: port.AgentLiveHealth{
				Live:              true,
				StartTimeUnixNano: 777,
				Healthy:           true,
			},
		},
	}

	var be *brancherr.BranchError
	if _, err := uc.Execute(context.Background(), GetAgentDiagnosticsRequest{AgentID: agentID, FollowStream: true, ActorID: "ops-1"}); !errors.As(err, &be) || be.Tag != "BRANCH[G06-P01-FullAgentLogStreaming]" {
		t.Fatalf("expected FullAgentLogStreaming branch, got %v", err)
	}
	if _, err := uc.Execute(context.Background(), GetAgentDiagnosticsRequest{AgentID: agentID, RemoteShell: true, ActorID: "ops-1"}); !errors.As(err, &be) || be.Tag != "BRANCH[G06-P01-RemoteShellAndPprof]" {
		t.Fatalf("expected RemoteShellAndPprof branch, got %v", err)
	}

	res, err := uc.Execute(context.Background(), GetAgentDiagnosticsRequest{AgentID: agentID, ActorID: "ops-1"})
	if err != nil {
		t.Fatalf("GetAgentDiagnostics failed: %v", err)
	}
	if res.OverallHealthy || !res.Redacted || res.StartTimeUnixNano != 777 || len(res.ErrorLogs) != 1 {
		t.Fatalf("unexpected diagnostics result: %+v", res)
	}
	if strings.Contains(res.ErrorLogs[0], "sk_live_abc") || strings.Contains(res.ComponentsHealth[0].LastError, "secret-xyz") {
		t.Fatalf("Layer 2 redaction missed secret: %+v", res)
	}
}

func TestRestartCollectorIdempotencyCooldownAndVerification(t *testing.T) {
	agentID := "11111111-1111-4111-8111-111111111111"
	now := time.Date(2026, 12, 9, 1, 0, 0, 0, time.UTC)
	ctrl := &stubControlClient{
		hasLive: true,
		live:    port.AgentLiveHealth{Live: true, RestartSupported: true, Healthy: true, StartTimeUnixNano: 1000},
		prev:    1000,
	}
	store := newMemRestartStore()
	restartUC := RestartCollectorUseCase{
		Control:  ctrl,
		Store:    store,
		Cooldown: 60 * time.Second,
		Now:      func() time.Time { return now },
	}
	queryUC := GetRestartOperationUseCase{Control: ctrl, Store: store, Now: func() time.Time { return now }}
	reconciler := RestartHealthReconciler{Store: store, Now: func() time.Time { return now }}

	var be *brancherr.BranchError
	if _, err := restartUC.Execute(context.Background(), RestartCollectorRequest{AgentID: agentID, IdempotencyKey: "k1", HostReboot: true, ActorID: "ops-1"}); !errors.As(err, &be) || be.Tag != "BRANCH[G06-P02-HostOSReboot]" {
		t.Fatalf("expected HostOSReboot branch, got %v", err)
	}
	if _, err := restartUC.Execute(context.Background(), RestartCollectorRequest{AgentID: agentID, IdempotencyKey: "k1", UpgradeBinary: true, ActorID: "ops-1"}); !errors.As(err, &be) || be.Tag != "BRANCH[G06-P02-RemoteBinaryPackageUpgrade]" {
		t.Fatalf("expected RemoteBinaryPackageUpgrade branch, got %v", err)
	}

	op, err := restartUC.Execute(context.Background(), RestartCollectorRequest{AgentID: agentID, IdempotencyKey: "idem-1", ActorID: "ops-1"})
	if err != nil || op.Status != domain.RestartStatusPending || ctrl.sent != 1 {
		t.Fatalf("expected PENDING restart op, got %+v err=%v", op, err)
	}

	// Idempotent replay returns same operation without re-sending command.
	replay, err := restartUC.Execute(context.Background(), RestartCollectorRequest{AgentID: agentID, IdempotencyKey: "idem-1", ActorID: "ops-1"})
	if err != nil || replay.OperationID != op.OperationID || ctrl.sent != 1 {
		t.Fatalf("expected idempotent replay, got %+v err=%v sent=%d", replay, err, ctrl.sent)
	}

	// Different Idempotency-Key inside cooldown is rejected with RESTART_COOLDOWN.
	now = now.Add(15 * time.Second)
	_, err = restartUC.Execute(context.Background(), RestartCollectorRequest{AgentID: agentID, IdempotencyKey: "idem-2", ActorID: "ops-1"})
	if !errors.As(err, &be) || be.Reason != "RESTART_COOLDOWN" {
		t.Fatalf("expected RESTART_COOLDOWN branch error, got %v", err)
	}

	// Health event with new StartTimeUnixNano + Healthy=true transitions PENDING -> VERIFIED_HEALTHY.
	ctrl.live.StartTimeUnixNano = 2000
	if err := reconciler.OnHealthReported(context.Background(), agentID, true, 2000, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	polled, err := queryUC.Execute(context.Background(), op.OperationID)
	if err != nil || polled.Status != domain.RestartStatusVerifiedHealthy || polled.NewStartTimeUnixNano != 2000 {
		t.Fatalf("expected VERIFIED_HEALTHY, got %+v err=%v", polled, err)
	}

	// Deadline-derived FAILED when no post-restart healthy start time arrives before VerifyDeadline.
	now = now.Add(2 * time.Minute)
	opTimeout, err := restartUC.Execute(context.Background(), RestartCollectorRequest{AgentID: agentID, IdempotencyKey: "idem-timeout", ActorID: "ops-1"})
	if err != nil || opTimeout.Status != domain.RestartStatusPending {
		t.Fatalf("expected PENDING timeout op, got %+v err=%v", opTimeout, err)
	}
	ctrl.live.StartTimeUnixNano = 2000 // unchanged relative to opTimeout.PreviousStartTimeUnixNano
	now = opTimeout.VerifyDeadline.Add(time.Second)
	failedOp, err := queryUC.Execute(context.Background(), opTimeout.OperationID)
	if err != nil || failedOp.Status != domain.RestartStatusFailed {
		t.Fatalf("expected deadline-derived FAILED restart op, got %+v err=%v", failedOp, err)
	}
}
