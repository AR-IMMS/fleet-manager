//go:build supervisor

package supervisor_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	identityport "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	identitydomain "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	opsusecase "github.com/AR-IMMS/fleet-manager/internal/contexts/operations/application/usecase"
	opsdomain "github.com/AR-IMMS/fleet-manager/internal/contexts/operations/domain"
	opsadapters "github.com/AR-IMMS/fleet-manager/internal/contexts/operations/infrastructure/adapters"
	rolloutport "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	rolloutusecase "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/usecase"
	rolloutdomain "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
	rolloutadapters "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/infrastructure/adapters"
	rolloutrestate "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/infrastructure/restateclient"
	"github.com/AR-IMMS/fleet-manager/internal/shared/brancherr"
)

type memRestartOpStore struct {
	mu     sync.Mutex
	byID   map[string]opsdomain.RestartOperation
	byIdem map[string]opsdomain.RestartOperation
}

func newMemRestartOpStore() *memRestartOpStore {
	return &memRestartOpStore{
		byID:   make(map[string]opsdomain.RestartOperation),
		byIdem: make(map[string]opsdomain.RestartOperation),
	}
}

func (s *memRestartOpStore) GetByID(_ context.Context, id string) (opsdomain.RestartOperation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	op, ok := s.byID[id]
	if !ok {
		return opsdomain.RestartOperation{}, opsdomain.ErrOperationNotFound
	}
	return op, nil
}

func (s *memRestartOpStore) GetByIdempotencyKey(_ context.Context, key string) (opsdomain.RestartOperation, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	op, ok := s.byIdem[key]
	return op, ok, nil
}

func (s *memRestartOpStore) LatestForAgent(_ context.Context, agentID string) (opsdomain.RestartOperation, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var latest opsdomain.RestartOperation
	var ok bool
	for _, op := range s.byID {
		if op.AgentID == agentID && (!ok || op.RequestedAt.After(latest.RequestedAt)) {
			latest = op
			ok = true
		}
	}
	return latest, ok, nil
}

func (s *memRestartOpStore) CreatePending(_ context.Context, op opsdomain.RestartOperation) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.byIdem[op.IdempotencyKey]; exists {
		return opsdomain.ErrIdempotencyConflict
	}
	s.byID[op.OperationID] = op
	s.byIdem[op.IdempotencyKey] = op
	return nil
}

func (s *memRestartOpStore) UpdateVerification(_ context.Context, op opsdomain.RestartOperation) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.byID[op.OperationID]; !exists {
		return opsdomain.ErrOperationNotFound
	}
	s.byID[op.OperationID] = op
	s.byIdem[op.IdempotencyKey] = op
	return nil
}

func (s *memRestartOpStore) FindPendingByAgent(_ context.Context, agentID string) ([]opsdomain.RestartOperation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []opsdomain.RestartOperation
	for _, op := range s.byID {
		if op.AgentID == agentID && op.Status == opsdomain.RestartStatusPending {
			out = append(out, op)
		}
	}
	return out, nil
}

type healthObserverFunc func(context.Context, identityport.HealthReportEvent)

func (f healthObserverFunc) OnHealthReported(ctx context.Context, ev identityport.HealthReportEvent) {
	f(ctx, ev)
}

// TestDiagnosticsRedactionAndVerifiedRestartE2E exercises G06-P01 (dead exporter -> UNHEALTHY +
// bounded 2-layer redacted error logs) and G06-P02 (native CommandType_Restart -> StartTimeUnixNano change ->
// VERIFIED_HEALTHY + anti-storm RESTART_COOLDOWN) against real Supervisor v0.165.0 and ar-imms-otelcol.
func TestDiagnosticsRedactionAndVerifiedRestartE2E(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("custom Collector distribution diagnostics/restart test runs on Linux")
	}
	collector := os.Getenv("FLEET_CUSTOM_COLLECTOR_BIN")
	if collector == "" {
		t.Skip("FLEET_CUSTOM_COLLECTOR_BIN not set")
	}
	t.Setenv("FLEET_TEST_COLLECTOR_BIN", collector)

	deadPort := reserveTCPPort(t)
	otlpHTTPPort := reserveTCPPort(t)

	h := newHarness(t)
	h.reportComponents = true
	h.acceptsRestartCommand = true
	srv, _ := h.server(t, nil)

	revs := &memRevisionReader{items: map[string]rolloutport.RevisionSnapshot{}}
	store := &memAssignmentStore{byAgent: map[string]rolloutdomain.Assignment{}}
	reconcilerUC := rolloutusecase.AgentReconcilerUseCase{
		Revisions: revs,
		Delivery:  rolloutadapters.IdentityAgentDelivery{Registry: h.registry},
		Store:     store,
	}
	dispatcher, err := rolloutrestate.NewDirectDispatcher(reconcilerUC)
	if err != nil {
		t.Fatal(err)
	}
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

	opStore := newMemRestartOpStore()
	healthReconciler := opsusecase.RestartHealthReconciler{Store: opStore}
	h.registry.SetHealthObserver(healthObserverFunc(func(ctx context.Context, ev identityport.HealthReportEvent) {
		_ = healthReconciler.OnHealthReported(ctx, ev.AgentID.String(), ev.Healthy, ev.StartTimeUnixNano, ev.ReportedAt)
	}))

	stateDir := filepath.Join(h.root, "diag-state")
	h.start(t, h.endpoint(srv), stateDir)
	agentLogPath := filepath.Join(stateDir, "agent.log")

	agentID, err := identitydomain.ParseAgentID(testAgentID)
	if err != nil {
		t.Fatal(err)
	}
	waitCompatible(t, h, agentID, []identitydomain.ComponentRef{
		{Kind: "extension", Type: "arimms_diagnostics"},
		{Kind: "receiver", Type: "otlp"},
		{Kind: "exporter", Type: "otlp_http"},
	})

	// Push config with otlp_http pointing to closed deadPort and arimms_diagnostics reading Supervisor agent.log.
	revID := "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbb1"
	cfgYAML := fmt.Sprintf(`
extensions:
  arimms_diagnostics:
    max_log_lines: 200
    log_file: %q
receivers:
  otlp:
    protocols:
      http:
        endpoint: 127.0.0.1:%d
exporters:
  otlp_http:
    endpoint: http://127.0.0.1:%d
    retry_on_failure:
      enabled: false
service:
  extensions: [arimms_diagnostics]
  telemetry:
    metrics:
      level: none
  pipelines:
    traces:
      receivers: [otlp]
      exporters: [otlp_http]
`, agentLogPath, otlpHTTPPort, deadPort)
	revs.Put(revID, cfgYAML, []rolloutport.RevisionComponent{
		{Kind: "extension", Type: "arimms_diagnostics"},
		{Kind: "receiver", Type: "otlp"},
		{Kind: "exporter", Type: "otlp_http"},
	})
	if _, err := dispatcher.Assign(context.Background(), rolloutport.AssignCommand{
		AgentID:    testAgentID,
		RevisionID: revID,
		ManagedBy:  rolloutdomain.ManagedByManual,
		ActorID:    "ops-e2e",
	}); err != nil {
		t.Fatalf("Assign diagnostics config failed: %v", err)
	}
	waitAssignmentState(t, store, testAgentID, rolloutdomain.AssignmentStateEffective, 25*time.Second)

	// Send OTLP trace batch so otlp_http hits deadPort and emits real exporter failure into agent.log,
	// and also inject a synthetic error line containing fake secrets into agent.log to verify redaction.
	otlpURL := fmt.Sprintf("http://127.0.0.1:%d/v1/traces", otlpHTTPPort)
	spanPayload := []byte(`{"resourceSpans":[{"scopeSpans":[{"spans":[{"traceId":"0102030405060708090a0b0c0d0e0f10","spanId":"0102030405060708","name":"probe","kind":1,"startTimeUnixNano":"1700000000000000000","endTimeUnixNano":"1700000001000000000"}]}]}]}`)
	httpClient := &http.Client{Timeout: 2 * time.Second}
	for i := 0; i < 3; i++ {
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, otlpURL, bytes.NewReader(spanPayload))
		req.Header.Set("Content-Type", "application/json")
		if resp, rErr := httpClient.Do(req); rErr == nil {
			_ = resp.Body.Close()
		}
		time.Sleep(150 * time.Millisecond)
	}
	if f, oErr := os.OpenFile(agentLogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); oErr == nil {
		_, _ = fmt.Fprintf(f, "%s\terror\texporter/otlp_http\tExporting failed Authorization=Bearer e2e-super-secret-tok api_key=sk_live_e2e999\n", time.Now().UTC().Format(time.RFC3339))
		_ = f.Close()
	}

	controlClient := opsadapters.IdentityControlClient{Registry: h.registry}
	diagUC := opsusecase.GetAgentDiagnosticsUseCase{
		Client:  opsadapters.IdentityCustomMessageClient{Registry: h.registry},
		Control: controlClient,
	}

	var diagRes opsdomain.DiagnosticsResult
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		res, dErr := diagUC.Execute(context.Background(), opsusecase.GetAgentDiagnosticsRequest{
			AgentID:     testAgentID,
			MaxLogLines: 200,
			TimeoutMS:   3000,
			ActorID:     "ops-e2e",
		})
		if dErr == nil && !res.OverallHealthy && len(res.ErrorLogs) > 0 {
			diagRes = res
			break
		}
		if dErr != nil && !errors.Is(dErr, opsdomain.ErrCapabilityUnsupported) {
			t.Fatalf("GetAgentDiagnostics failed unexpectedly: %v", dErr)
		}
		time.Sleep(250 * time.Millisecond)
	}
	if diagRes.OverallHealthy || !diagRes.Redacted || len(diagRes.ErrorLogs) == 0 || len(diagRes.ErrorLogs) > 200 {
		t.Fatalf("expected unhealthy diagnostics with bounded redacted logs, got %+v", diagRes)
	}
	foundUnhealthyExporter := false
	for _, c := range diagRes.ComponentsHealth {
		if strings.Contains(c.ComponentID, "otlp_http") && c.Status == "UNHEALTHY" && !c.Healthy {
			foundUnhealthyExporter = true
		}
		if strings.Contains(c.LastError, "e2e-super-secret-tok") || strings.Contains(c.LastError, "sk_live_e2e999") {
			t.Fatalf("secret leaked in component last_error: %s", c.LastError)
		}
	}
	if !foundUnhealthyExporter {
		t.Fatalf("expected otlp_http exporter UNHEALTHY in diagnostics, got %+v", diagRes.ComponentsHealth)
	}
	for _, l := range diagRes.ErrorLogs {
		if strings.Contains(l, "e2e-super-secret-tok") || strings.Contains(l, "sk_live_e2e999") {
			t.Fatalf("secret leaked in diagnostics error_logs: %s", l)
		}
	}

	// G06-P02: Native OpAMP CommandType_Restart + StartTimeUnixNano proof + RESTART_COOLDOWN.
	snapBefore, live := controlClient.LiveHealth(testAgentID)
	if !live || !snapBefore.RestartSupported || snapBefore.StartTimeUnixNano == 0 {
		t.Fatalf("expected live agent advertising AcceptsRestartCommand with StartTimeUnixNano>0, got live=%v %+v", live, snapBefore)
	}

	restartUC := opsusecase.RestartCollectorUseCase{
		Control:  controlClient,
		Store:    opStore,
		Cooldown: 60 * time.Second,
	}
	queryUC := opsusecase.GetRestartOperationUseCase{
		Control: controlClient,
		Store:   opStore,
	}

	op, err := restartUC.Execute(context.Background(), opsusecase.RestartCollectorRequest{
		AgentID:        testAgentID,
		IdempotencyKey: "e2e-restart-key-1",
		ActorID:        "ops-e2e",
	})
	if err != nil || op.OperationID == "" || op.Status != opsdomain.RestartStatusPending {
		t.Fatalf("expected PENDING restart operation, got %+v err=%v", op, err)
	}
	if replay, rErr := restartUC.Execute(context.Background(), opsusecase.RestartCollectorRequest{
		AgentID:        testAgentID,
		IdempotencyKey: "e2e-restart-key-1",
		ActorID:        "ops-e2e",
	}); rErr != nil || replay.OperationID != op.OperationID {
		t.Fatalf("expected idempotent replay of %s, got %+v err=%v", op.OperationID, replay, rErr)
	}

	var be *brancherr.BranchError
	if _, cErr := restartUC.Execute(context.Background(), opsusecase.RestartCollectorRequest{
		AgentID:        testAgentID,
		IdempotencyKey: "e2e-restart-key-2",
		ActorID:        "ops-e2e",
	}); !errors.As(cErr, &be) || be.Reason != "RESTART_COOLDOWN" {
		t.Fatalf("expected RESTART_COOLDOWN inside cooldown window, got %v", cErr)
	}

	var verified opsdomain.RestartOperation
	verifyDeadline := time.Now().Add(25 * time.Second)
	for time.Now().Before(verifyDeadline) {
		polled, pErr := queryUC.Execute(context.Background(), op.OperationID)
		if pErr != nil {
			t.Fatalf("GetRestartOperation failed: %v", pErr)
		}
		if polled.Status == opsdomain.RestartStatusVerifiedHealthy {
			verified = polled
			break
		}
		if polled.Status == opsdomain.RestartStatusFailed {
			t.Fatalf("restart operation failed unexpectedly: %+v", polled)
		}
		time.Sleep(250 * time.Millisecond)
	}
	if verified.Status != opsdomain.RestartStatusVerifiedHealthy || verified.NewStartTimeUnixNano <= verified.PreviousStartTimeUnixNano {
		t.Fatalf("expected VERIFIED_HEALTHY with increased StartTimeUnixNano, got %+v", verified)
	}
	t.Logf("Verified native CommandType_Restart: operation=%s prevStart=%d newStart=%d", verified.OperationID, verified.PreviousStartTimeUnixNano, verified.NewStartTimeUnixNano)
}
