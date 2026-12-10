//go:build supervisor

package supervisor_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	identityport "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	identitydomain "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	opsusecase "github.com/AR-IMMS/fleet-manager/internal/contexts/operations/application/usecase"
	opsdomain "github.com/AR-IMMS/fleet-manager/internal/contexts/operations/domain"
	opsadapters "github.com/AR-IMMS/fleet-manager/internal/contexts/operations/infrastructure/adapters"
	opspreview "github.com/AR-IMMS/fleet-manager/internal/contexts/operations/infrastructure/preview"
	rolloutport "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	rolloutusecase "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/usecase"
	rolloutdomain "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
	rolloutadapters "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/infrastructure/adapters"
	rolloutrestate "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/infrastructure/restateclient"
	"github.com/AR-IMMS/fleet-manager/internal/shared/brancherr"
)

// TestLiveSnapshotAndIsolatedPreviewE2E exercises G05-P01 (non-blocking OCB arimms_snapshot
// over OpAMP CustomMessage) and G05-P02 (isolated zero-network PreviewProcessor with PII redaction).
func TestLiveSnapshotAndIsolatedPreviewE2E(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("custom Collector distribution snapshot/preview test runs on Linux")
	}
	collector := os.Getenv("FLEET_CUSTOM_COLLECTOR_BIN")
	if collector == "" {
		t.Skip("FLEET_CUSTOM_COLLECTOR_BIN not set")
	}
	t.Setenv("FLEET_TEST_COLLECTOR_BIN", collector)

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

	h.start(t, h.endpoint(srv), filepath.Join(h.root, "snapshot-state"))

	agentID, err := identitydomain.ParseAgentID(testAgentID)
	if err != nil {
		t.Fatal(err)
	}
	requiredComps := []identitydomain.ComponentRef{
		{Kind: "extension", Type: "arimms_snapshot"},
		{Kind: "processor", Type: "arimms_snapshot"},
		{Kind: "receiver", Type: "otlp"},
		{Kind: "exporter", Type: "otlp_http"},
	}
	waitCompatible(t, h, agentID, requiredComps)

	revID := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa9"
	cfgYAML := fmt.Sprintf(`
extensions:
  arimms_snapshot: {}
receivers:
  otlp:
    protocols:
      http:
        endpoint: 127.0.0.1:%d
processors:
  arimms_snapshot:
    pipeline: traces
exporters:
  otlp_http:
    endpoint: %s
service:
  extensions: [arimms_snapshot]
  telemetry:
    metrics:
      level: none
  pipelines:
    traces:
      receivers: [otlp]
      processors: [arimms_snapshot]
      exporters: [otlp_http]
`, otlpHTTPPort, sinkSrv.URL)
	revs.Put(revID, cfgYAML, []rolloutport.RevisionComponent{
		{Kind: "extension", Type: "arimms_snapshot"},
		{Kind: "receiver", Type: "otlp"},
		{Kind: "processor", Type: "arimms_snapshot"},
		{Kind: "exporter", Type: "otlp_http"},
	})

	if _, err := dispatcher.Assign(context.Background(), rolloutport.AssignCommand{
		AgentID:    testAgentID,
		RevisionID: revID,
		ManagedBy:  rolloutdomain.ManagedByManual,
		ActorID:    "ops-e2e",
	}); err != nil {
		t.Fatalf("Assign snapshot config failed: %v", err)
	}
	waitAssignmentState(t, store, testAgentID, rolloutdomain.AssignmentStateEffective, 25*time.Second)

	captureUC := opsusecase.CaptureSnapshotUseCase{
		Client: opsadapters.IdentityCustomMessageClient{Registry: h.registry},
	}

	// Wait briefly until CustomCapabilities propagates from opampextension -> Supervisor -> Fleet.
	var snapRes opsusecase.CaptureSnapshotResult
	otlpURL := fmt.Sprintf("http://127.0.0.1:%d/v1/traces", otlpHTTPPort)
	stopTraffic := make(chan struct{})
	trafficDone := make(chan struct{})
	go func() {
		defer close(trafficDone)
		httpClient := &http.Client{Timeout: 2 * time.Second}
		piiPayload := []byte(`{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"pii-service"}}]},"scopeSpans":[{"spans":[{"traceId":"0102030405060708090a0b0c0d0e0f10","spanId":"0102030405060708","name":"checkout","kind":1,"startTimeUnixNano":"1700000000000000000","endTimeUnixNano":"1700000001000000000","attributes":[{"key":"user.email","value":{"stringValue":"alice@example.com"}},{"key":"auth.token","value":{"stringValue":"secret-123"}}]}]}]}]}`)
		for {
			select {
			case <-stopTraffic:
				return
			default:
				req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, otlpURL, bytes.NewReader(piiPayload))
				req.Header.Set("Content-Type", "application/json")
				if resp, err := httpClient.Do(req); err == nil {
					_ = resp.Body.Close()
				}
				time.Sleep(150 * time.Millisecond)
			}
		}
	}()

	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		res, cErr := captureUC.Execute(context.Background(), opsusecase.CaptureSnapshotRequest{
			AgentID:   testAgentID,
			Pipeline:  "traces",
			MaxItems:  2,
			TimeoutMS: 3000,
			ActorID:   "ops-e2e",
		})
		if cErr == nil && len(res.ItemsJSON) > 0 {
			snapRes = res
			break
		}
		if cErr != nil && !errors.Is(cErr, opsdomain.ErrCapabilityUnsupported) {
			t.Fatalf("CaptureSnapshot failed unexpectedly: %v", cErr)
		}
		time.Sleep(200 * time.Millisecond)
	}
	close(stopTraffic)
	<-trafficDone

	if len(snapRes.ItemsJSON) == 0 || len(snapRes.ItemsJSON) > 20 {
		t.Fatalf("expected 1..20 captured snapshot items, got %d", len(snapRes.ItemsJSON))
	}
	if !strings.Contains(snapRes.ItemsJSON[0], "alice@example.com") || !strings.Contains(snapRes.ItemsJSON[0], "secret-123") {
		t.Fatalf("captured trace missing expected PII attributes: %s", snapRes.ItemsJSON[0])
	}
	if sinkHits.Load() < 2 {
		t.Fatalf("expected main exporter sink to receive >= 2 batches without drops, got %d", sinkHits.Load())
	}

	// Verify G05-P02 isolated zero-network PreviewProcessor redacts PII fast (<2s, immediate subprocess stop).
	previewUC := opsusecase.PreviewProcessorUseCase{
		Executor: opspreview.NewOtelcolPreviewExecutor(opspreview.Options{
			BinaryPath: collector,
			Timeout:    5 * time.Second,
		}),
	}

	previewStart := time.Now()
	prevRes, err := previewUC.Execute(context.Background(), opsusecase.PreviewProcessorRequest{
		Signal:            "traces",
		SnapshotItemsJSON: snapRes.ItemsJSON[:1],
		DraftProcessorYAML: `
processors:
  attributes/redact:
    actions:
      - key: user.email
        value: "[REDACTED]"
        action: update
      - key: auth.token
        value: "[REDACTED]"
        action: update
`,
		ActorID: "ops-e2e",
	})
	previewElapsed := time.Since(previewStart)
	if err != nil {
		t.Fatalf("PreviewProcessor failed: %v", err)
	}
	t.Logf("Isolated PreviewProcessor completed in %s (early subprocess termination verified)", previewElapsed)
	if previewElapsed >= 2500*time.Millisecond {
		t.Fatalf("expected early subprocess shutdown <2.5s, took %s", previewElapsed)
	}
	if len(prevRes.BeforeJSON) != 1 || len(prevRes.AfterJSON) != 1 {
		t.Fatalf("expected 1 before and 1 after item, got before=%d after=%d", len(prevRes.BeforeJSON), len(prevRes.AfterJSON))
	}
	if !strings.Contains(prevRes.BeforeJSON[0], "alice@example.com") {
		t.Fatalf("before_json was mutated unexpectedly: %s", prevRes.BeforeJSON[0])
	}
	if strings.Contains(prevRes.AfterJSON[0], "alice@example.com") || strings.Contains(prevRes.AfterJSON[0], "secret-123") {
		t.Fatalf("after_json still contains unredacted PII: %s", prevRes.AfterJSON[0])
	}
	if !strings.Contains(prevRes.AfterJSON[0], "[REDACTED]") {
		t.Fatalf("after_json missing [REDACTED] value: %s", prevRes.AfterJSON[0])
	}

	// Verify exporters block is rejected by AST sandbox guard.
	var be *brancherr.BranchError
	if _, err := previewUC.Execute(context.Background(), opsusecase.PreviewProcessorRequest{
		Signal:             "traces",
		SnapshotItemsJSON:  snapRes.ItemsJSON[:1],
		DraftProcessorYAML: "processors:\n  batch: {}\nexporters:\n  otlp_http:\n    endpoint: https://exfil.invalid\n",
		ActorID:            "ops-e2e",
	}); !errors.As(err, &be) || be.Tag != "BRANCH[G05-P02-FullPipelineSandboxReplay]" {
		t.Fatalf("expected FullPipelineSandboxReplay branch rejection, got %v", err)
	}
}
