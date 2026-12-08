package grpc

import (
	"context"
	"net"
	"testing"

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
	after []string
	err   error
}

func (s stubExec) Execute(context.Context, string, []string, string) ([]string, []string, error) {
	return s.after, nil, s.err
}

func dialOpsBufConn(t *testing.T, client stubClient, exec stubExec) fleetoperationsv1.OperationsServiceClient {
	t.Helper()
	h, err := NewHandler(Dependencies{
		Capture: usecase.CaptureSnapshotUseCase{Client: client},
		Preview: usecase.PreviewProcessorUseCase{Executor: exec},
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

func extractBranchTag(err error) string {
	for _, detail := range status.Convert(err).Details() {
		if ei, ok := detail.(*errdetails.ErrorInfo); ok {
			return ei.GetMetadata()["branchTag"]
		}
	}
	return ""
}
