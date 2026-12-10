package grpc

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/application/usecase"
	fleetoperationsv1 "github.com/AR-IMMS/fleet-manager/internal/gen/fleet/operations/v1"
	"google.golang.org/grpc/metadata"
)

func TestZeroSecretLeakAcrossDiagnosticsAndPreviewGRPCResponses(t *testing.T) {
	t.Parallel()

	const (
		bearerCanary   = "sk_live_canary_bearer_99887766"
		apiKeyCanary   = "canary_" + "apikey_secret_12345"
		passwordCanary = "canary_password_xyz789"
	)

	diagPayload, _ := json.Marshal(map[string]any{
		"agent_id":             "11111111-1111-4111-8111-111111111111",
		"overall_healthy":      false,
		"start_time_unix_nano": 1700000000000,
		"components_health": []map[string]any{
			{
				"component_id": "exporter/otlphttp",
				"kind":         "exporter",
				"pipeline":     "traces",
				"status":       "StatusPermanentError",
				"healthy":      false,
				"last_error":   "auth failed Authorization: Bearer " + bearerCanary + " password=" + passwordCanary,
			},
		},
		"error_logs": []string{
			"failed request with Authorization: Bearer " + bearerCanary,
			"config rejected api_key=" + apiKeyCanary + " password=" + passwordCanary,
		},
		"truncated": false,
	})

	h, err := NewHandler(Dependencies{
		Capture: usecase.CaptureSnapshotUseCase{Client: stubClient{}},
		Preview: usecase.PreviewProcessorUseCase{Executor: stubExec{
			after: []string{`{"resourceSpans":[],"attributes":{"auth":"[REDACTED]"}}`},
			warnings: []string{
				"warn: header Authorization: Bearer " + bearerCanary,
				"error: exporter failed with api_key=" + apiKeyCanary + " password=" + passwordCanary,
			},
		}},
		Diagnostics: usecase.GetAgentDiagnosticsUseCase{Client: stubClient{resp: diagPayload}, Control: &stubCtrl{}},
		Restart:     usecase.RestartCollectorUseCase{Control: &stubCtrl{}, Store: newStubOpStore()},
		RestartQuery: usecase.GetRestartOperationUseCase{
			Control: &stubCtrl{},
			Store:   newStubOpStore(),
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-arimms-actor-id", "audit-gate"))
	diagResp, err := h.GetAgentDiagnostics(ctx, &fleetoperationsv1.GetAgentDiagnosticsRequest{
		AgentId:     "11111111-1111-4111-8111-111111111111",
		MaxLogLines: 50,
	})
	if err != nil {
		t.Fatalf("GetAgentDiagnostics failed: %v", err)
	}
	if !diagResp.GetRedacted() {
		t.Fatal("expected Redacted=true on GetAgentDiagnosticsResponse")
	}

	joinedDiag := strings.Join(diagResp.GetErrorLogs(), "\n")
	for _, comp := range diagResp.GetComponentsHealth() {
		joinedDiag += "\n" + comp.GetLastError()
	}
	for _, secret := range []string{bearerCanary, apiKeyCanary, passwordCanary} {
		if strings.Contains(joinedDiag, secret) {
			t.Fatalf("canary secret leaked in diagnostics response (%s): %s", secret, joinedDiag)
		}
	}
	if !strings.Contains(joinedDiag, "[REDACTED]") {
		t.Fatalf("expected [REDACTED] marker in diagnostics output: %s", joinedDiag)
	}

	previewResp, err := h.PreviewProcessor(ctx, &fleetoperationsv1.PreviewProcessorRequest{
		Signal:             "traces",
		SnapshotItemsJson:  []string{`{"resourceSpans":[]}`},
		DraftProcessorYaml: "processors:\n  attributes/redact:\n    actions:\n      - key: auth\n        action: update\n        value: '[REDACTED]'\n",
	})
	if err != nil {
		t.Fatalf("PreviewProcessor failed: %v", err)
	}
	previewJoined := strings.Join(previewResp.GetAfterJson(), "\n") + "\n" + strings.Join(previewResp.GetWarnings(), "\n")
	if len(previewResp.GetWarnings()) != 2 {
		t.Fatalf("expected 2 redacted preview warnings, got %v", previewResp.GetWarnings())
	}
	for _, secret := range []string{bearerCanary, apiKeyCanary, passwordCanary} {
		if strings.Contains(previewJoined, secret) {
			t.Fatalf("canary secret leaked in preview response (%s): %s", secret, previewJoined)
		}
	}
	if !strings.Contains(strings.Join(previewResp.GetWarnings(), "\n"), "[REDACTED]") {
		t.Fatalf("expected [REDACTED] marker in preview warnings: %v", previewResp.GetWarnings())
	}

	_ = port.CustomMessageClient(stubClient{})
}
