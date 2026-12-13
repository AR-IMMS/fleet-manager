//go:build supervisor

package supervisor_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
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

type memRevisionReader struct {
	mu    sync.RWMutex
	items map[string]rolloutport.RevisionSnapshot
}

func (m *memRevisionReader) Put(id, rawYAML string, components []rolloutport.RevisionComponent) rolloutport.RevisionSnapshot {
	sum := sha256.Sum256([]byte(rawYAML))
	snap := rolloutport.RevisionSnapshot{
		RevisionID:         id,
		SHA256:             hex.EncodeToString(sum[:]),
		RawYAML:            rawYAML,
		RequiredComponents: components,
	}
	m.mu.Lock()
	m.items[id] = snap
	m.mu.Unlock()
	return snap
}

func (m *memRevisionReader) GetValidatedRevision(_ context.Context, id string) (rolloutport.RevisionSnapshot, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	snap, ok := m.items[id]
	if !ok {
		return rolloutport.RevisionSnapshot{}, rolloutdomain.ErrRevisionNotFound
	}
	return snap, nil
}

type memAssignmentStore struct {
	mu      sync.RWMutex
	byAgent map[string]rolloutdomain.Assignment
}

func (m *memAssignmentStore) GetByAgentID(_ context.Context, agentID string) (rolloutdomain.Assignment, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	a, ok := m.byAgent[agentID]
	if !ok {
		return rolloutdomain.Assignment{}, rolloutdomain.ErrAssignmentNotFound
	}
	return a, nil
}

func (m *memAssignmentStore) Upsert(_ context.Context, a rolloutdomain.Assignment) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.byAgent[a.AgentID] = a
	return nil
}

func (m *memAssignmentStore) ListPolicyManaged(context.Context) ([]rolloutdomain.Assignment, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []rolloutdomain.Assignment
	for _, a := range m.byAgent {
		if a.ManagedBy == rolloutdomain.ManagedByPolicy {
			out = append(out, a)
		}
	}
	return out, nil
}

func (m *memAssignmentStore) ListPending(context.Context) ([]rolloutdomain.Assignment, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []rolloutdomain.Assignment
	for _, a := range m.byAgent {
		if a.DeriveState() == rolloutdomain.AssignmentStatePending {
			out = append(out, a)
		}
	}
	return out, nil
}

func (m *memAssignmentStore) FindByAgentIDs(_ context.Context, ids []string) (map[string]rolloutdomain.Assignment, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make(map[string]rolloutdomain.Assignment, len(ids))
	for _, id := range ids {
		if a, ok := m.byAgent[id]; ok {
			out[id] = a
		}
	}
	return out, nil
}

type observerFunc func(context.Context, identityport.RemoteConfigReport)

func (f observerFunc) OnRemoteConfigReported(ctx context.Context, r identityport.RemoteConfigReport) {
	f(ctx, r)
}

// TestRemoteConfigConvergenceAndRollback exercises G02-P05 + G02-P06 end-to-end
// against the official OpAMP Supervisor v0.165.0 and real OCB Collector binary.
func TestRemoteConfigConvergenceAndRollback(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("custom Collector distribution remote config test runs on Linux")
	}
	collector := os.Getenv("FLEET_CUSTOM_COLLECTOR_BIN")
	if collector == "" {
		if os.Getenv("FLEET_REQUIRE_CUSTOM_COLLECTOR") == "true" {
			t.Fatal("FLEET_CUSTOM_COLLECTOR_BIN required")
		}
		t.Skip("custom Collector not supplied")
	}
	t.Setenv("FLEET_TEST_COLLECTOR_BIN", collector)

	// Start downstream OTLP/HTTP trace capture sink to prove real telemetry flow after apply/rollback.
	var sinkHits atomic.Int64
	sinkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 1<<20))
		sinkHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(sinkSrv.Close)

	otlpHTTPPort := reserveTCPPort(t)
	h := newHarness(t)
	h.reportComponents = true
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
		t.Fatalf("NewDirectDispatcher failed: %v", err)
	}
	h.registry.SetRemoteConfigObserver(observerFunc(func(_ context.Context, report identityport.RemoteConfigReport) {
		t.Logf("opamp report: seq=%d hasStatus=%v status=%s reportedHash=%s eff=%v effHash=%s hasHealth=%v healthy=%v err=%q",
			report.Sequence, report.HasRemoteConfigStatus, report.Status, report.ReportedHashHex,
			report.EffectiveConfigPresent, report.EffectiveConfigHashHex, report.HasHealth, report.CurrentHealthy, report.ErrorMessage)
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

	h.start(t, h.endpoint(srv), filepath.Join(h.root, "remote-config-state"))

	agentID, err := identitydomain.ParseAgentID(testAgentID)
	if err != nil {
		t.Fatal(err)
	}
	requiredV1 := []identitydomain.ComponentRef{
		{Kind: "receiver", Type: "otlp"},
		{Kind: "processor", Type: "batch"},
		{Kind: "exporter", Type: "otlphttp"},
		{Kind: "extension", Type: "opamp"},
	}
	waitCompatible(t, h, agentID, requiredV1)

	v1ID := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	v1YAML := fmt.Sprintf(`
receivers:
  otlp:
    protocols:
      http:
        endpoint: 127.0.0.1:%d
processors:
  batch:
    timeout: 100ms
exporters:
  otlphttp:
    endpoint: %s
service:
  pipelines:
    traces:
      receivers: [otlp]
      processors: [batch]
      exporters: [otlphttp]
`, otlpHTTPPort, sinkSrv.URL)
	v1Snap := revs.Put(v1ID, v1YAML, []rolloutport.RevisionComponent{
		{Kind: "receiver", Type: "otlp"},
		{Kind: "processor", Type: "batch"},
		{Kind: "exporter", Type: "otlphttp"},
	})

	assigned, err := dispatcher.Assign(context.Background(), rolloutport.AssignCommand{
		AgentID:    testAgentID,
		RevisionID: v1ID,
		ManagedBy:  rolloutdomain.ManagedByManual,
		ActorID:    "e2e-operator",
	})
	if err != nil {
		t.Fatalf("Assign v1 failed: %v", err)
	}
	if assigned.State != rolloutdomain.AssignmentStatePending {
		t.Fatalf("expected PENDING immediately after Assign, got %s", assigned.State)
	}

	converged := waitAssignmentState(t, store, testAgentID, rolloutdomain.AssignmentStateConverged, 25*time.Second)
	if converged.ReportedHash != v1Snap.SHA256 || converged.EffectiveHash == "" {
		t.Fatalf("unexpected converged v1 assignment: %+v", converged)
	}
	sendOTLPHTTPTraceAndAwaitSink(t, fmt.Sprintf("http://127.0.0.1:%d/v1/traces", otlpHTTPPort), &sinkHits, 1)

	// Push runtime-broken v2 (binds invalid address/port) -> FAILED, Collector keeps running v1.
	v2ID := "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	v2YAML := `
receivers:
  otlp:
    protocols:
      http:
        endpoint: 256.256.256.256:99999
exporters:
  nop: {}
service:
  pipelines:
    traces:
      receivers: [otlp]
      exporters: [nop]
`
	revs.Put(v2ID, v2YAML, []rolloutport.RevisionComponent{
		{Kind: "receiver", Type: "otlp"},
		{Kind: "exporter", Type: "nop"},
	})
	if _, err := dispatcher.Assign(context.Background(), rolloutport.AssignCommand{
		AgentID:       testAgentID,
		RevisionID:    v2ID,
		ManagedBy:     rolloutdomain.ManagedByManual,
		ActorID:       "e2e-operator",
		ForceOverride: true,
	}); err != nil {
		t.Fatalf("Assign v2 failed unexpectedly at push stage: %v", err)
	}
	failed := waitAssignmentState(t, store, testAgentID, rolloutdomain.AssignmentStateError, 25*time.Second)
	if failed.PreviousRevisionID != v1ID || failed.LastError == "" {
		t.Fatalf("expected ERROR preserving previous_revision_id=%s and error, got %+v", v1ID, failed)
	}

	// Rollback -> restores v1 -> CONVERGED + OTLP delivery continues.
	if _, err := dispatcher.Rollback(context.Background(), rolloutport.RollbackCommand{
		AgentID: testAgentID,
		ActorID: "e2e-operator",
	}); err != nil {
		t.Fatalf("Rollback failed: %v", err)
	}
	restored := waitAssignmentState(t, store, testAgentID, rolloutdomain.AssignmentStateConverged, 25*time.Second)
	if restored.DesiredRevisionID != v1ID || restored.ReportedHash != v1Snap.SHA256 {
		t.Fatalf("unexpected rollback converged assignment: %+v", restored)
	}
	sendOTLPHTTPTraceAndAwaitSink(t, fmt.Sprintf("http://127.0.0.1:%d/v1/traces", otlpHTTPPort), &sinkHits, 2)
}

func waitCompatible(t *testing.T, h *opampHarness, agentID identitydomain.AgentID, required []identitydomain.ComponentRef) {
	t.Helper()
	deadline := time.Now().Add(supervisorStartLimit)
	for time.Now().Before(deadline) {
		if h.registry.CheckCompatibility(agentID, testEnrollmentID, required, time.Now().UTC()).Compatible {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("timed out waiting for Supervisor runtime compatibility")
}

func waitAssignmentState(t *testing.T, store *memAssignmentStore, agentID string, want rolloutdomain.AssignmentState, timeout time.Duration) rolloutdomain.Assignment {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if a, err := store.GetByAgentID(context.Background(), agentID); err == nil && a.State == want {
			return a
		}
		time.Sleep(100 * time.Millisecond)
	}
	last, _ := store.GetByAgentID(context.Background(), agentID)
	t.Fatalf("timed out waiting for state %s; last=%+v", want, last)
	return rolloutdomain.Assignment{}
}

func sendOTLPHTTPTraceAndAwaitSink(t *testing.T, url string, hits *atomic.Int64, wantMin int64) {
	t.Helper()
	payload := []byte(`{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"e2e-test"}}]},"scopeSpans":[{"spans":[{"traceId":"0102030405060708090a0b0c0d0e0f10","spanId":"0102030405060708","name":"probe","kind":1,"startTimeUnixNano":"1700000000000000000","endTimeUnixNano":"1700000001000000000"}]}]}]}`)
	client := &http.Client{Timeout: 2 * time.Second}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, url, bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
		if hits.Load() >= wantMin {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("OTLP/HTTP trace did not reach sink >= %d (got=%d)", wantMin, hits.Load())
}

func reserveTCPPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port
}
