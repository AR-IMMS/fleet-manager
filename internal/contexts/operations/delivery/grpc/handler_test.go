package grpc

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/domain"
	fleetoperationsv1 "github.com/AR-IMMS/fleet-manager/internal/gen/fleet/operations/v1"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

type stubClient struct {
	resp []byte
	err  error
}

func (s stubClient) SendCustomMessage(context.Context, string, string, string, string, []byte) ([]byte, error) {
	return s.resp, s.err
}

type stubExec struct {
	after    []string
	warnings []string
	err      error
}

func (s stubExec) Execute(context.Context, string, []string, string) ([]string, []string, error) {
	return s.after, s.warnings, s.err
}

type stubCtrl struct {
	live    port.AgentLiveHealth
	hasLive bool
	prev    uint64
	err     error
}

func (s *stubCtrl) LiveHealth(string) (port.AgentLiveHealth, bool) { return s.live, s.hasLive }
func (s *stubCtrl) SendRestartCommand(context.Context, string) (uint64, error) {
	return s.prev, s.err
}

type stubOpStore struct {
	byID   map[string]domain.RestartOperation
	byIdem map[string]domain.RestartOperation
}

func newStubOpStore() *stubOpStore {
	return &stubOpStore{byID: make(map[string]domain.RestartOperation), byIdem: make(map[string]domain.RestartOperation)}
}
func (s *stubOpStore) GetByID(_ context.Context, id string) (domain.RestartOperation, error) {
	op, ok := s.byID[id]
	if !ok {
		return domain.RestartOperation{}, domain.ErrOperationNotFound
	}
	return op, nil
}
func (s *stubOpStore) GetByIdempotencyKey(_ context.Context, key string) (domain.RestartOperation, bool, error) {
	op, ok := s.byIdem[key]
	return op, ok, nil
}
func (s *stubOpStore) LatestForAgent(_ context.Context, agentID string) (domain.RestartOperation, bool, error) {
	var latest domain.RestartOperation
	var ok bool
	for _, op := range s.byID {
		if op.AgentID == agentID && (!ok || op.RequestedAt.After(latest.RequestedAt)) {
			latest = op
			ok = true
		}
	}
	return latest, ok, nil
}
func (s *stubOpStore) CreatePending(_ context.Context, op domain.RestartOperation) error {
	s.byID[op.OperationID] = op
	s.byIdem[op.IdempotencyKey] = op
	return nil
}
func (s *stubOpStore) UpdateVerification(_ context.Context, op domain.RestartOperation) error {
	s.byID[op.OperationID] = op
	s.byIdem[op.IdempotencyKey] = op
	return nil
}
func (s *stubOpStore) FindPendingByAgent(context.Context, string) ([]domain.RestartOperation, error) {
	return nil, nil
}

func dialOpsBufConn(t *testing.T, client stubClient, exec stubExec) fleetoperationsv1.OperationsServiceClient {
	return dialOpsBufConnWithControl(t, client, exec, &stubCtrl{}, newStubOpStore())
}

func dialOpsBufConnWithControl(t *testing.T, client stubClient, exec stubExec, ctrl *stubCtrl, store *stubOpStore) fleetoperationsv1.OperationsServiceClient {
	t.Helper()
	h, err := NewHandler(Dependencies{
		Capture:      usecase.CaptureSnapshotUseCase{Client: client},
		Preview:      usecase.PreviewProcessorUseCase{Executor: exec},
		Diagnostics:  usecase.GetAgentDiagnosticsUseCase{Client: client, Control: ctrl},
		Restart:      usecase.RestartCollectorUseCase{Control: ctrl, Store: store, Cooldown: time.Minute},
		RestartQuery: usecase.GetRestartOperationUseCase{Control: ctrl, Store: store},
	})
	if err != nil {
		t.Fatal(err)
	}
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	h.Register(srv)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() {
		srv.Stop()
		_ = lis.Close()
	})
	conn, err := grpc.NewClient(
		"passthrough:///bufconn",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return fleetoperationsv1.NewOperationsServiceClient(conn)
}

func TestOperationsServiceGRPCRoundTripAndErrors(t *testing.T) {
	client := dialOpsBufConn(t,
		stubClient{resp: []byte(`{"correlation_id":"s1","signal":"traces","items":[{"email":"a@b.c"}],"truncated":false}`)},
		stubExec{after: []string{`{"email":"[REDACTED]"}`}},
	)
	agentID := "11111111-1111-4111-8111-111111111111"

	// Missing actor metadata -> PermissionDenied.
	if _, err := client.CaptureSnapshot(context.Background(), &fleetoperationsv1.CaptureSnapshotRequest{AgentId: agentID}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("expected PermissionDenied without actor, got %v", err)
	}

	ctx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs(metadataActorIDKey, "ops-1"))

	// ContinuousStream -> Unimplemented + BRANCH[G05-P01-ContinuousLiveTapStreaming].
	_, err := client.CaptureSnapshot(ctx, &fleetoperationsv1.CaptureSnapshotRequest{AgentId: agentID, ContinuousStream: true})
	if status.Code(err) != codes.Unimplemented || extractBranchTag(err) != "BRANCH[G05-P01-ContinuousLiveTapStreaming]" {
		t.Fatalf("expected ContinuousLiveTapStreaming branch, got %v", err)
	}

	snapResp, err := client.CaptureSnapshot(ctx, &fleetoperationsv1.CaptureSnapshotRequest{AgentId: agentID, Pipeline: "traces"})
	if err != nil || len(snapResp.GetItemsJson()) != 1 {
		t.Fatalf("CaptureSnapshot failed: %+v err=%v", snapResp, err)
	}

	prevResp, err := client.PreviewProcessor(ctx, &fleetoperationsv1.PreviewProcessorRequest{
		Signal:             "traces",
		SnapshotItemsJson:  snapResp.GetItemsJson(),
		DraftProcessorYaml: "processors:\n  attributes:\n",
	})
	if err != nil || prevResp.GetBeforeJson()[0] != `{"email":"a@b.c"}` || prevResp.GetAfterJson()[0] != `{"email":"[REDACTED]"}` {
		t.Fatalf("PreviewProcessor failed: %+v err=%v", prevResp, err)
	}

	// Branch guard error propagation from executor -> FailedPrecondition + ErrorInfo.
	clientErr := dialOpsBufConn(t, stubClient{}, stubExec{err: domain.ErrFullPipelineSandboxReplay("exporters")})
	_, err = clientErr.PreviewProcessor(ctx, &fleetoperationsv1.PreviewProcessorRequest{
		Signal:             "traces",
		SnapshotItemsJson:  []string{`{}`},
		DraftProcessorYaml: "exporters:\n  nop:\n",
	})
	if status.Code(err) != codes.FailedPrecondition || extractBranchTag(err) != "BRANCH[G05-P02-FullPipelineSandboxReplay]" {
		t.Fatalf("expected FullPipelineSandboxReplay FailedPrecondition, got %v", err)
	}
}

func TestOperationsServiceDiagnosticsAndRestartGRPC(t *testing.T) {
	agentID := "11111111-1111-4111-8111-111111111111"
	ctrl := &stubCtrl{
		hasLive: true,
		live:    port.AgentLiveHealth{Live: true, RestartSupported: true, Healthy: true, StartTimeUnixNano: 1000},
		prev:    1000,
	}
	store := newStubOpStore()
	client := dialOpsBufConnWithControl(
		t,
		stubClient{resp: []byte(`{"correlation_id":"d1","overall_healthy":false,"start_time_unix_nano":1000,"components_health":[{"component_id":"otlp_http","kind":"exporter","status":"UNHEALTHY","healthy":false,"last_error":"Bearer leak-token"}],"error_logs":["error api_key=rawsecret"],"truncated":false,"redacted":true}`)},
		stubExec{},
		ctrl,
		store,
	)

	ctx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs(metadataActorIDKey, "ops-1"))
	diagResp, err := client.GetAgentDiagnostics(ctx, &fleetoperationsv1.GetAgentDiagnosticsRequest{AgentId: agentID})
	if err != nil || !diagResp.GetRedacted() || diagResp.GetOverallHealthy() {
		t.Fatalf("GetAgentDiagnostics failed: %+v err=%v", diagResp, err)
	}

	ctxWithIdem := metadata.NewOutgoingContext(context.Background(), metadata.Pairs(metadataActorIDKey, "ops-1", metadataIdempotencyKeyKey, "11111111-2222-4333-8444-555555555555"))
	restartResp, err := client.RestartCollector(ctxWithIdem, &fleetoperationsv1.RestartCollectorRequest{AgentId: agentID})
	if err != nil || restartResp.GetStatus() != "PENDING" {
		t.Fatalf("RestartCollector failed: %+v err=%v", restartResp, err)
	}

	// Simulate healthy restart completion and poll GetRestartOperation.
	ctrl.live.StartTimeUnixNano = 2000
	polled, err := client.GetRestartOperation(ctx, &fleetoperationsv1.GetRestartOperationRequest{OperationId: restartResp.GetOperationId()})
	if err != nil || polled.GetStatus() != "VERIFIED_HEALTHY" || polled.GetNewStartTimeUnixNano() != 2000 {
		t.Fatalf("GetRestartOperation failed: %+v err=%v", polled, err)
	}

	// Second restart with new key during cooldown -> FailedPrecondition (Reason: RESTART_COOLDOWN).
	_, err = client.RestartCollector(ctx, &fleetoperationsv1.RestartCollectorRequest{AgentId: agentID, IdempotencyKey: "22222222-2222-4333-8444-555555555555"})
	if status.Code(err) != codes.FailedPrecondition || extractReason(err) != "RESTART_COOLDOWN" {
		t.Fatalf("expected RESTART_COOLDOWN FailedPrecondition, got %v", err)
	}
}

func extractReason(err error) string {
	for _, detail := range status.Convert(err).Details() {
		if ei, ok := detail.(*errdetails.ErrorInfo); ok {
			return ei.GetReason()
		}
	}
	return ""
}

func extractBranchTag(err error) string {
	for _, detail := range status.Convert(err).Details() {
		if ei, ok := detail.(*errdetails.ErrorInfo); ok {
			return ei.GetMetadata()["branchTag"]
		}
	}
	return ""
}
