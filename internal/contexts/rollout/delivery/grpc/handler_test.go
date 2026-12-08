package grpc

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/infrastructure/restateclient"
	fleetrolloutv1 "github.com/AR-IMMS/fleet-manager/internal/gen/fleet/rollout/v1"
	"github.com/AR-IMMS/fleet-manager/internal/shared/brancherr"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

const (
	grpcAgentID = "11111111-1111-4111-8111-111111111111"
	grpcRev1ID  = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	grpcRev2ID  = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
)

type memRevReader struct {
	items map[string]port.RevisionSnapshot
}

func (m memRevReader) GetValidatedRevision(_ context.Context, id string) (port.RevisionSnapshot, error) {
	rev, ok := m.items[id]
	if !ok {
		return port.RevisionSnapshot{}, domain.ErrRevisionNotFound
	}
	return rev, nil
}

type memStore struct {
	byAgent map[string]domain.Assignment
}

func (s *memStore) GetByAgentID(_ context.Context, id string) (domain.Assignment, error) {
	a, ok := s.byAgent[id]
	if !ok {
		return domain.Assignment{}, domain.ErrAssignmentNotFound
	}
	return a, nil
}

func (s *memStore) Upsert(_ context.Context, a domain.Assignment) error {
	s.byAgent[a.AgentID] = a
	return nil
}

type stubDelivery struct {
	compat port.CompatibilityCheck
}

func (d stubDelivery) CheckLiveCompatibility(context.Context, string, []port.RevisionComponent) (port.CompatibilityCheck, error) {
	return d.compat, nil
}

func (d stubDelivery) PushRemoteConfig(context.Context, string, string, []byte, []byte) error {
	return nil
}

func dialRolloutBufConn(t *testing.T, compat port.CompatibilityCheck) (fleetrolloutv1.RolloutServiceClient, port.ReconcilerDispatcher) {
	t.Helper()
	h1 := strings.Repeat("1", 64)
	h2 := strings.Repeat("2", 64)
	store := &memStore{byAgent: map[string]domain.Assignment{}}
	uc := usecase.AgentReconcilerUseCase{
		Revisions: memRevReader{items: map[string]port.RevisionSnapshot{
			grpcRev1ID: {RevisionID: grpcRev1ID, SHA256: h1, RawYAML: "receivers:\n  otlp:\n"},
			grpcRev2ID: {RevisionID: grpcRev2ID, SHA256: h2, RawYAML: "receivers:\n  nop:\n"},
		}},
		Delivery: stubDelivery{compat: compat},
		Store:    store,
	}
	dispatcher, err := restateclient.NewDirectDispatcher(uc)
	if err != nil {
		t.Fatalf("NewDirectDispatcher failed: %v", err)
	}
	handler, err := NewHandler(Dependencies{Dispatcher: dispatcher})
	if err != nil {
		t.Fatalf("NewHandler failed: %v", err)
	}
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	handler.Register(srv)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() {
		srv.Stop()
		_ = lis.Close()
	})
	conn, err := grpc.NewClient(
		"passthrough:///bufconn",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
			return lis.Dial()
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("grpc.NewClient failed: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return fleetrolloutv1.NewRolloutServiceClient(conn), dispatcher
}

func TestRolloutServiceAssignConvergeFailAndRollback(t *testing.T) {
	client, dispatcher := dialRolloutBufConn(t, port.CompatibilityCheck{
		EnrollmentID: "enroll-1",
		Live:         true,
		OS:           "linux",
		Compatible:   true,
	})

	// Missing actor metadata fails closed.
	if _, err := client.AssignAgent(context.Background(), &fleetrolloutv1.AssignAgentRequest{
		AgentId:    grpcAgentID,
		RevisionId: grpcRev1ID,
	}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("expected PermissionDenied without x-arimms-actor-id, got %v", err)
	}

	ctx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs(metadataActorIDKey, "operator-1"))

	// Assign v1 -> RECEIVED.
	res1, err := client.AssignAgent(ctx, &fleetrolloutv1.AssignAgentRequest{
		AgentId:        grpcAgentID,
		RevisionId:     grpcRev1ID,
		IdempotencyKey: "idem-assign-v1-0001",
	})
	if err != nil || res1.GetAssignment().GetState() != fleetrolloutv1.AssignmentState_ASSIGNMENT_STATE_RECEIVED {
		t.Fatalf("Assign v1 unexpected: res=%+v err=%v", res1, err)
	}

	// Edge-case: Message N = APPLIED, Message N+1 = EffectiveConfig + Healthy -> EFFECTIVE.
	h1 := strings.Repeat("1", 64)
	if err := dispatcher.NotifyStatus(ctx, port.StatusNotification{
		AgentID: grpcAgentID,
		Report:  domain.StatusReport{EnrollmentID: "enroll-1", HasRemoteConfigStatus: true, ReportedHashHex: h1, Status: "APPLIED", ReportedAt: time.Now().UTC()},
	}); err != nil {
		t.Fatal(err)
	}
	if err := dispatcher.NotifyStatus(ctx, port.StatusNotification{
		AgentID: grpcAgentID,
		Report:  domain.StatusReport{EnrollmentID: "enroll-1", EffectiveConfigPresent: true, EffectiveConfigHashHex: strings.Repeat("e", 64), CurrentHealthy: true, ReportedAt: time.Now().UTC()},
	}); err != nil {
		t.Fatal(err)
	}

	got1, err := client.GetAssignment(ctx, &fleetrolloutv1.GetAssignmentRequest{AgentId: grpcAgentID})
	if err != nil || got1.GetAssignment().GetState() != fleetrolloutv1.AssignmentState_ASSIGNMENT_STATE_EFFECTIVE {
		t.Fatalf("expected EFFECTIVE after split status+effective messages, got %+v err=%v", got1, err)
	}

	// Assign v2 -> FAIL -> Rollback -> ReleaseManual.
	if _, err := client.AssignAgent(ctx, &fleetrolloutv1.AssignAgentRequest{AgentId: grpcAgentID, RevisionId: grpcRev2ID}); err != nil {
		t.Fatal(err)
	}
	if err := dispatcher.NotifyStatus(ctx, port.StatusNotification{
		AgentID: grpcAgentID,
		Report:  domain.StatusReport{EnrollmentID: "enroll-1", HasRemoteConfigStatus: true, ReportedHashHex: strings.Repeat("2", 64), Status: "FAILED", ErrorMessage: "bad port"},
	}); err != nil {
		t.Fatal(err)
	}
	rb, err := client.RollbackAgent(ctx, &fleetrolloutv1.RollbackAgentRequest{AgentId: grpcAgentID, IdempotencyKey: "idem-rollback-0001"})
	if err != nil || rb.GetAssignment().GetDesiredRevisionId() != grpcRev1ID {
		t.Fatalf("Rollback failed: %+v err=%v", rb, err)
	}

	rel, err := client.ReleaseManualOwnership(ctx, &fleetrolloutv1.ReleaseManualOwnershipRequest{AgentId: grpcAgentID})
	if err != nil || rel.GetAssignment().GetManagedBy() != fleetrolloutv1.ManagedBy_MANAGED_BY_POLICY {
		t.Fatalf("ReleaseManualOwnership failed: %+v err=%v", rel, err)
	}
}

func TestRolloutServiceNonLinuxBranchErrorInfo(t *testing.T) {
	client, _ := dialRolloutBufConn(t, port.CompatibilityCheck{
		EnrollmentID: "enroll-1",
		Live:         true,
		OS:           "windows",
	})
	ctx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs(metadataActorIDKey, "operator-1"))
	_, err := client.AssignAgent(ctx, &fleetrolloutv1.AssignAgentRequest{AgentId: grpcAgentID, RevisionId: grpcRev1ID})
	st := status.Convert(err)
	if st.Code() != codes.FailedPrecondition {
		t.Fatalf("expected FailedPrecondition for non-Linux target, got %s (%v)", st.Code(), err)
	}
	var info *errdetails.ErrorInfo
	for _, d := range st.Details() {
		if ei, ok := d.(*errdetails.ErrorInfo); ok {
			info = ei
		}
	}
	if info == nil || info.Metadata["branchTag"] != "BRANCH[G02-P05-NonLinuxRemoteConfig]" {
		t.Fatalf("expected NonLinux branchTag in ErrorInfo, got %+v", info)
	}
	if !errors.Is(brancherr.NewDeferred("X", "BRANCH[G02-P05-ConfigFragmentComposition]", "x"), brancherr.ErrBranchDeferred) {
		t.Fatal("expected deferred branch check")
	}
}
