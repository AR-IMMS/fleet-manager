package grpc

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	fleetv1 "github.com/AR-IMMS/fleet-manager/internal/gen/fleet/v1"
	"github.com/AR-IMMS/fleet-manager/internal/platform/grpcapi"
	"github.com/AR-IMMS/fleet-manager/internal/platform/testutil/pki"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

const (
	testAgentID      = "11111111-1111-4111-8111-111111111111"
	testSecondAgent  = "22222222-2222-4222-8222-222222222222"
	testEnrollmentID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
)

type stubStore struct {
	createResp  domain.EnrollmentInvitation
	createErr   error
	lastCreate  domain.EnrollmentInvitation
	cancelErr   error
	cancelledID string
	cancelledOp string
	statusResp  domain.EnrollmentStatusSummary
	statusErr   error
	agentResp   domain.EnrollmentInstallation
	agentErr    error
	pageResp    port.InstallationPage
	pageErr     error
	lastQuery   port.InstallationListQuery
	nodeResp    domain.EnrollmentInstallation
	nodeErr     error
	closeResp   port.EnrollmentGateTransition
	closeErr    error
	completeErr error
	summaryResp domain.InventorySummary
	summaryErr  error
}

func (s *stubStore) CreateInvitation(_ context.Context, inv domain.EnrollmentInvitation) (domain.EnrollmentInvitation, error) {
	s.lastCreate = inv
	return s.createResp, s.createErr
}
func (s *stubStore) CancelInvitation(_ context.Context, id, op string) error {
	s.cancelledID, s.cancelledOp = id, op
	return s.cancelErr
}
func (s *stubStore) Enroll(context.Context, domain.EnrollmentAttempt) (domain.EnrollmentResult, error) {
	return domain.EnrollmentResult{}, nil
}
func (s *stubStore) Recover(context.Context, string, string, string) (domain.EnrollmentResult, error) {
	return domain.EnrollmentResult{}, nil
}
func (s *stubStore) GetStatus(context.Context, string) (domain.EnrollmentStatusSummary, error) {
	return s.statusResp, s.statusErr
}
func (s *stubStore) GetInstallationByAgentID(context.Context, string) (domain.EnrollmentInstallation, error) {
	return s.agentResp, s.agentErr
}
func (s *stubStore) GetActiveInstallationByNode(context.Context, string) (domain.EnrollmentInstallation, error) {
	return s.nodeResp, s.nodeErr
}
func (s *stubStore) ListInstallations(_ context.Context, q port.InstallationListQuery) (port.InstallationPage, error) {
	s.lastQuery = q
	return s.pageResp, s.pageErr
}
func (s *stubStore) CloseGate(context.Context, string, string) (port.EnrollmentGateTransition, error) {
	return s.closeResp, s.closeErr
}
func (s *stubStore) CompleteGate(context.Context, string, string, int64, domain.EnrollmentGateStatus) error {
	return s.completeErr
}
func (s *stubStore) GetInventorySummary(_ context.Context, now, _ time.Time, _ port.InventorySummarySessionSnapshot) (domain.InventorySummary, error) {
	if s.summaryErr != nil {
		return domain.InventorySummary{}, s.summaryErr
	}
	resp := s.summaryResp
	if resp.GeneratedAt.IsZero() {
		resp.GeneratedAt = now
	}
	return resp, nil
}

func newBufConnClient(t *testing.T, store *stubStore, coreCN string) fleetv1.FleetServiceClient {
	t.Helper()
	lifetimes := usecase.EnrollmentLifetimes{
		DefaultInviteTTL: 10 * time.Minute,
		MaximumInviteTTL: time.Hour,
		RecoveryTTL:      time.Hour,
	}
	handler, err := NewHandler(Dependencies{
		Create:  usecase.CreateInvitationUseCase{Store: store, Lifetimes: lifetimes},
		Cancel:  usecase.CancelInvitationUseCase{Store: store, Lifetimes: lifetimes},
		Gate:    usecase.ManageEnrollmentGateUseCase{Store: store, Lifetimes: lifetimes},
		Queries: usecase.QueryEnrollmentUseCase{Reader: store, Lifetimes: lifetimes},
		Summary: usecase.GetInventorySummaryUseCase{Reader: store},
	})
	if err != nil {
		t.Fatalf("NewHandler error: %v", err)
	}
	certs := pki.New(t)
	srv, err := grpcapi.NewServer(grpcapi.ServerOptions{
		ListenAddress: "127.0.0.1:0",
		TLSCertFile:   certs.Server.CertFile,
		TLSKeyFile:    certs.Server.KeyFile,
		ClientCAFile:  certs.ClientCAFile,
		AllowedCoreCN: coreCN,
	}, handler)
	if err != nil {
		t.Fatalf("grpcapi.NewServer error: %v", err)
	}
	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("srv.Start error: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	conn, err := grpc.NewClient(
		srv.Addr().String(),
		grpc.WithTransportCredentials(credentials.NewTLS(certs.Client(&certs.Core))),
	)
	if err != nil {
		t.Fatalf("grpc.NewClient error: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return fleetv1.NewFleetServiceClient(conn)
}

func TestFleetServiceAllEightRPCsAndValidation(t *testing.T) {
	expires := time.Now().UTC().Add(15 * time.Minute).Truncate(time.Second)
	store := &stubStore{
		createResp: domain.EnrollmentInvitation{
			OperationID:  "op-create-1",
			InvitationID: "inv-1",
			NodeID:       "node-1",
			Status:       domain.InvitationPending,
			Secret:       "secret-token-value",
			ExpiresAt:    expires,
		},
		statusResp: domain.EnrollmentStatusSummary{
			OperationID:  "op-create-1",
			InvitationID: "inv-1",
			NodeID:       "node-1",
			Status:       "EXCHANGED",
			AgentID:      testAgentID,
			EnrollmentID: testEnrollmentID,
		},
		agentResp: domain.EnrollmentInstallation{
			InstallationID: testAgentID,
			NodeID:         "node-1",
			Status:         "ACTIVE",
			EnrollmentID:   testEnrollmentID,
		},
		pageResp: port.InstallationPage{
			Items: []domain.EnrollmentInstallation{
				{InstallationID: testAgentID, NodeID: "node-1", Status: "ACTIVE", EnrollmentID: testEnrollmentID},
				{InstallationID: testSecondAgent, Status: "UNKNOWN"},
			},
			NextCursor: testSecondAgent,
		},
		nodeResp: domain.EnrollmentInstallation{
			InstallationID: testAgentID,
			NodeID:         "node-1",
			Status:         "ACTIVE",
			EnrollmentID:   testEnrollmentID,
		},
		closeResp: port.EnrollmentGateTransition{
			NodeID:               "node-1",
			OperationID:          "op-gate-1",
			Version:              7,
			PreviousState:        domain.EnrollmentGateOpen,
			ActiveInstallationID: testAgentID,
			ActiveBindingID:      testEnrollmentID,
		},
	}
	client := newBufConnClient(t, store, "fleet-core")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	ttl := uint32(900)
	target := testAgentID
	createResp, err := client.CreateInvitation(ctx, &fleetv1.CreateInvitationRequest{
		OperationId:         "op-create-1",
		NodeId:              "node-1",
		ActorId:             "operator-1",
		IdempotencyKey:      "idempotency-key-1234",
		RequestedTtlSeconds: &ttl,
		TargetAgentId:       &target,
	})
	if err != nil {
		t.Fatalf("CreateInvitation error: %v", err)
	}
	if store.lastCreate.CorePrincipalID != "fleet-core" || store.lastCreate.TargetAgentID != testAgentID {
		t.Fatalf("CreateInvitation store args = %+v", store.lastCreate)
	}
	if createResp.Status != fleetv1.EnrollmentOperationStatus_ENROLLMENT_OPERATION_STATUS_PENDING ||
		createResp.InvitationToken != "secret-token-value" || !createResp.ExpiresAt.AsTime().Equal(expires) {
		t.Fatalf("unexpected CreateInvitation response: %+v", createResp)
	}

	if _, err := client.CancelInvitation(ctx, &fleetv1.CancelInvitationRequest{
		InvitationId: "inv-1",
		OperationId:  "op-cancel-1",
	}); err != nil {
		t.Fatalf("CancelInvitation error: %v", err)
	}
	if store.cancelledID != "inv-1" || store.cancelledOp != "op-cancel-1" {
		t.Fatalf("CancelInvitation captured (%q, %q)", store.cancelledID, store.cancelledOp)
	}

	opResp, err := client.GetEnrollmentOperation(ctx, &fleetv1.GetEnrollmentOperationRequest{OperationId: "op-create-1"})
	if err != nil {
		t.Fatalf("GetEnrollmentOperation error: %v", err)
	}
	if opResp.GetOperation().GetStatus() != fleetv1.EnrollmentOperationStatus_ENROLLMENT_OPERATION_STATUS_EXCHANGED ||
		opResp.GetOperation().GetAgentId() != testAgentID ||
		opResp.GetOperation().GetEnrollmentId() != testEnrollmentID {
		t.Fatalf("unexpected operation response: %+v", opResp)
	}

	agentResp, err := client.GetAgent(ctx, &fleetv1.GetAgentRequest{AgentId: testAgentID})
	if err != nil {
		t.Fatalf("GetAgent error: %v", err)
	}
	if agentResp.GetAgent().GetTrustStatus() != fleetv1.TrustStatus_TRUST_STATUS_ACTIVE ||
		agentResp.GetAgent().GetEnrollmentId() != testEnrollmentID {
		t.Fatalf("unexpected GetAgent response: %+v", agentResp)
	}
	limit := uint32(10)
	nodeFilter := "node-1"
	statusFilter := fleetv1.TrustStatus_TRUST_STATUS_ACTIVE
	listResp, err := client.ListAgents(ctx, &fleetv1.ListAgentsRequest{
		Limit:       &limit,
		NodeId:      &nodeFilter,
		TrustStatus: &statusFilter,
	})
	if err != nil {
		t.Fatalf("ListAgents error: %v", err)
	}
	if len(listResp.Items) != 2 || listResp.GetNextCursor() != testSecondAgent ||
		listResp.Items[1].TrustStatus != fleetv1.TrustStatus_TRUST_STATUS_UNKNOWN ||
		listResp.Items[1].EnrollmentId != nil || listResp.Items[1].NodeId != nil {
		t.Fatalf("unexpected ListAgents response: %+v", listResp)
	}
	byNodeResp, err := client.GetActiveAgentByNode(ctx, &fleetv1.GetActiveAgentByNodeRequest{NodeId: "node-1"})
	if err != nil {
		t.Fatalf("GetActiveAgentByNode error: %v", err)
	}
	if byNodeResp.GetAgent().GetAgentId() != testAgentID {
		t.Fatalf("unexpected GetActiveAgentByNode response: %+v", byNodeResp)
	}

	closeResp, err := client.CloseEnrollmentGate(ctx, &fleetv1.CloseEnrollmentGateRequest{
		NodeId: "node-1", OperationId: "op-gate-1",
	})
	if err != nil {
		t.Fatalf("CloseEnrollmentGate error: %v", err)
	}
	if closeResp.GateVersion != 7 || closeResp.PreviousState != fleetv1.GateState_GATE_STATE_OPEN ||
		closeResp.GetActiveEnrollment().GetEnrollmentId() != testEnrollmentID {
		t.Fatalf("unexpected CloseEnrollmentGate response: %+v", closeResp)
	}

	if _, err := client.CompleteEnrollmentGate(ctx, &fleetv1.CompleteEnrollmentGateRequest{
		NodeId: "node-1", OperationId: "op-gate-1", GateVersion: 7, State: fleetv1.GateState_GATE_STATE_OPEN,
	}); err != nil {
		t.Fatalf("CompleteEnrollmentGate error: %v", err)
	}

	store.summaryResp = domain.InventorySummary{
		GeneratedAt:                     expires,
		TotalAgents:                     6,
		ActiveNodes:                     3,
		OnlineActiveAgents:              2,
		OfflineActiveAgents:             1,
		UnknownConnectivityActiveAgents: 1,
		StaleAgents24h:                  1,
		RecentlyEnrolled24h:             2,
		ByStatus:                        domain.TrustStatusCounts{Active: 4, Revoked: 1, Unknown: 1},
		ByConfigState:                   domain.ConfigStateCounts{Effective: 1, InProgress: 1, Failed: 1, DriftOrConflict: 0, Unassigned: 1},
	}
	sumResp, err := client.GetInventorySummary(ctx, &fleetv1.GetInventorySummaryRequest{})
	if err != nil {
		t.Fatalf("GetInventorySummary error: %v", err)
	}
	if sumResp.GetTotalAgents() != 6 || sumResp.GetActiveNodes() != 3 ||
		sumResp.GetOnlineActiveAgents() != 2 || sumResp.GetOfflineActiveAgents() != 1 ||
		sumResp.GetUnknownConnectivityActiveAgents() != 1 || sumResp.GetStaleAgents_24H() != 1 ||
		sumResp.GetRecentlyEnrolled_24H() != 2 || !sumResp.GetGeneratedAt().AsTime().Equal(expires) ||
		sumResp.GetByStatus().GetActive() != 4 || sumResp.GetByStatus().GetRevoked() != 1 || sumResp.GetByStatus().GetUnknown() != 1 ||
		sumResp.GetByConfigState().GetEffective() != 1 || sumResp.GetByConfigState().GetInProgress() != 1 ||
		sumResp.GetByConfigState().GetFailed() != 1 || sumResp.GetByConfigState().GetUnassigned() != 1 {
		t.Fatalf("unexpected GetInventorySummary response: %+v", sumResp)
	}

	// Validation error mappings -> InvalidArgument
	empty := ""
	badStatus := fleetv1.TrustStatus_TRUST_STATUS_UNKNOWN
	for _, call := range []error{
		func() error {
			_, err := client.CreateInvitation(ctx, &fleetv1.CreateInvitationRequest{
				OperationId: "op-1", NodeId: "node-1", ActorId: "actor", IdempotencyKey: "1234567890123456", TargetAgentId: &empty,
			})
			return err
		}(),
		func() error {
			_, err := client.GetAgent(ctx, &fleetv1.GetAgentRequest{AgentId: "NOT-A-UUID"})
			return err
		}(),
		func() error {
			_, err := client.ListAgents(ctx, &fleetv1.ListAgentsRequest{TrustStatus: &badStatus})
			return err
		}(),
		func() error {
			_, err := client.CompleteEnrollmentGate(ctx, &fleetv1.CompleteEnrollmentGateRequest{
				NodeId: "node-1", OperationId: "op-1", GateVersion: maxSafeJSInteger + 1, State: fleetv1.GateState_GATE_STATE_OPEN,
			})
			return err
		}(),
	} {
		if status.Code(call) != codes.InvalidArgument {
			t.Fatalf("expected InvalidArgument, got %v (%v)", status.Code(call), call)
		}
	}

	// Domain error mappings -> NotFound / FailedPrecondition / Unavailable / Internal
	for _, tc := range []struct {
		domainErr error
		wantCode  codes.Code
	}{
		{domain.ErrEnrollmentNotFound, codes.NotFound},
		{domain.ErrEnrollmentConflict, codes.FailedPrecondition},
		{domain.ErrInvitationExpired, codes.FailedPrecondition},
		{domain.ErrEnrollmentUnavailable, codes.Unavailable},
		{errors.New("sensitive driver stack"), codes.Internal},
	} {
		store.agentErr = tc.domainErr
		_, err := client.GetAgent(ctx, &fleetv1.GetAgentRequest{AgentId: testAgentID})
		if status.Code(err) != tc.wantCode {
			t.Fatalf("error %v mapped to code=%v, want %v", tc.domainErr, status.Code(err), tc.wantCode)
		}
	}
}

func TestGeneratedFleetContractExcludesUnapprovedInventoryFields(t *testing.T) {
	agentFields := (&fleetv1.AgentView{}).ProtoReflect().Descriptor().Fields()
	if agentFields.ByName("inventory") != nil {
		t.Fatal("AgentView includes inventory outside the pinned G01.2 proto")
	}

	listFields := (&fleetv1.ListAgentsRequest{}).ProtoReflect().Descriptor().Fields()
	if listFields.ByName("search") != nil {
		t.Error("ListAgentsRequest includes proposed field search outside the pinned G01.2 proto")
	}
	if listFields.ByName("connectivity_status") != nil {
		t.Error("ListAgentsRequest includes proposed field connectivity_status outside the pinned G01.2 proto")
	}
	if listFields.ByName("health_status") != nil {
		t.Error("ListAgentsRequest includes proposed field health_status outside the pinned G01.2 proto")
	}
}

func TestHandlerRejectsMissingTLSPrincipalWithoutInterceptor(t *testing.T) {
	store := &stubStore{}
	lifetimes := usecase.EnrollmentLifetimes{DefaultInviteTTL: time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: time.Hour}
	handler, err := NewHandler(Dependencies{
		Create:  usecase.CreateInvitationUseCase{Store: store, Lifetimes: lifetimes},
		Cancel:  usecase.CancelInvitationUseCase{Store: store, Lifetimes: lifetimes},
		Gate:    usecase.ManageEnrollmentGateUseCase{Store: store, Lifetimes: lifetimes},
		Queries: usecase.QueryEnrollmentUseCase{Reader: store, Lifetimes: lifetimes},
		Summary: usecase.GetInventorySummaryUseCase{Reader: store},
	})
	if err != nil {
		t.Fatal(err)
	}
	listener := bufconn.Listen(1024 * 1024)
	srv := grpc.NewServer()
	handler.Register(srv)
	go func() { _ = srv.Serve(listener) }()
	t.Cleanup(func() { srv.Stop(); _ = listener.Close() })
	conn, err := grpc.NewClient("passthrough:///buf", grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
		return listener.DialContext(ctx)
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_, err = fleetv1.NewFleetServiceClient(conn).GetAgent(context.Background(), &fleetv1.GetAgentRequest{AgentId: testAgentID})
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("expected Unauthenticated without mTLS principal, got %v", status.Code(err))
	}
	_, err = fleetv1.NewFleetServiceClient(conn).GetInventorySummary(context.Background(), &fleetv1.GetInventorySummaryRequest{})
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("expected Unauthenticated without mTLS principal on GetInventorySummary, got %v", status.Code(err))
	}
}
