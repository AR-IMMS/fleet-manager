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
	"google.golang.org/genproto/googleapis/rpc/errdetails"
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
	createResp   domain.EnrollmentInvitation
	createErr    error
	lastCreate   domain.EnrollmentInvitation
	cancelErr    error
	cancelledID  string
	agentResp    domain.EnrollmentInstallation
	agentErr     error
	pageResp     port.InstallationPage
	pageErr      error
	lastQuery    port.InstallationListQuery
	nodeResp     domain.EnrollmentInstallation
	nodeErr      error
	revokeCmds   []port.RevokeAgentCommand
	revokeErr    error
	summaryResp  domain.InventorySummary
	summaryErr   error
	invPageResp  port.InvitationPage
	invPageErr   error
	lastInvQuery port.InvitationListQuery
}

func (s *stubStore) CreateInvitation(_ context.Context, inv domain.EnrollmentInvitation) (domain.EnrollmentInvitation, error) {
	s.lastCreate = inv
	return s.createResp, s.createErr
}
func (s *stubStore) CancelInvitation(_ context.Context, id string) (domain.CancelledInvitation, error) {
	s.cancelledID = id
	return domain.CancelledInvitation{InvitationID: id, Status: domain.InvitationCancelled}, s.cancelErr
}
func (s *stubStore) Enroll(context.Context, domain.EnrollmentAttempt) (domain.EnrollmentResult, error) {
	return domain.EnrollmentResult{}, nil
}
func (s *stubStore) Recover(context.Context, string, string, string) (domain.EnrollmentResult, error) {
	return domain.EnrollmentResult{}, nil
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
func (s *stubStore) ListInvitations(_ context.Context, q port.InvitationListQuery) (port.InvitationPage, error) {
	s.lastInvQuery = q
	return s.invPageResp, s.invPageErr
}
func (s *stubStore) RevokeAgent(_ context.Context, cmd port.RevokeAgentCommand) error {
	s.revokeCmds = append(s.revokeCmds, cmd)
	return s.revokeErr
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
		Revoke:  usecase.RevokeAgentUseCase{Store: store},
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

func TestFleetServiceAllRPCsAndValidation(t *testing.T) {
	expires := time.Now().UTC().Add(15 * time.Minute).Truncate(time.Second)
	store := &stubStore{
		createResp: domain.EnrollmentInvitation{
			InvitationID: "inv-1",
			NodeID:       "node-1",
			Status:       domain.InvitationPending,
			Secret:       "secret-token-value",
			ExpiresAt:    expires,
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
	}
	client := newBufConnClient(t, store, "fleet-core")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	ttl := uint32(900)
	target := testAgentID
	createResp, err := client.CreateInvitation(ctx, &fleetv1.CreateInvitationRequest{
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
	}); err != nil {
		t.Fatalf("CancelInvitation error: %v", err)
	}
	if store.cancelledID != "inv-1" {
		t.Fatalf("CancelInvitation captured %q", store.cancelledID)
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

	if _, err := client.RevokeAgent(ctx, &fleetv1.RevokeAgentRequest{
		AgentId: testAgentID, EnrollmentId: testEnrollmentID, NodeId: "node-1", Reason: "MANUAL_UNLINK",
	}); err != nil {
		t.Fatalf("RevokeAgent (enrolled) error: %v", err)
	}
	if _, err := client.RevokeAgent(ctx, &fleetv1.RevokeAgentRequest{
		NodeId: "node-pending", Reason: "ASSET_RETIRED",
	}); err != nil {
		t.Fatalf("RevokeAgent (pending-only empty agent/enrollment) error: %v", err)
	}
	if len(store.revokeCmds) != 2 || store.revokeCmds[0].AgentID != testAgentID || store.revokeCmds[1].NodeID != "node-pending" || store.revokeCmds[1].AgentID != "" {
		t.Fatalf("unexpected RevokeAgent calls: %+v", store.revokeCmds)
	}

	store.summaryResp = domain.InventorySummary{
		GeneratedAt: expires,
		Lifecycle: domain.LifecycleSummary{
			TotalAgents:         7,
			ActiveNodes:         4,
			RecentlyEnrolled24h: 2,
			ByTrustStatus:       domain.TrustStatusCounts{Active: 6, Revoked: 1},
		},
		Connectivity: domain.ConnectivitySummary{
			ByStatus:   domain.ConnectivityStatusCounts{Online: 2, Offline: 4},
			OnlineRate: 0.3333,
			Stale24h:   1,
		},
		Configuration: domain.ConfigurationSummary{
			ByState: domain.ConfigStateCounts{Converged: 2, Pending: 1, Error: 1, Unassigned: 2},
		},
	}
	sumResp, err := client.GetInventorySummary(ctx, &fleetv1.GetInventorySummaryRequest{})
	if err != nil {
		t.Fatalf("GetInventorySummary error: %v", err)
	}
	if !sumResp.GetGeneratedAt().AsTime().Equal(expires) ||
		sumResp.GetLifecycle().GetTotalAgents() != 7 || sumResp.GetLifecycle().GetActiveNodes() != 4 ||
		sumResp.GetLifecycle().GetRecentlyEnrolled_24H() != 2 ||
		sumResp.GetLifecycle().GetByTrustStatus().GetActive() != 6 || sumResp.GetLifecycle().GetByTrustStatus().GetRevoked() != 1 ||
		sumResp.GetConnectivity().GetByStatus().GetOnline() != 2 || sumResp.GetConnectivity().GetByStatus().GetOffline() != 4 ||
		sumResp.GetConnectivity().GetOnlineRate() != 0.3333 || sumResp.GetConnectivity().GetStale_24H() != 1 ||
		sumResp.GetConfiguration().GetByState().GetConverged() != 2 || sumResp.GetConfiguration().GetByState().GetPending() != 1 ||
		sumResp.GetConfiguration().GetByState().GetError() != 1 || sumResp.GetConfiguration().GetByState().GetUnassigned() != 2 {
		t.Fatalf("unexpected GetInventorySummary response: %+v", sumResp)
	}

	// Validation error mappings -> InvalidArgument
	empty := ""
	badStatus := fleetv1.TrustStatus_TRUST_STATUS_UNKNOWN
	for _, call := range []error{
		func() error {
			_, err := client.CreateInvitation(ctx, &fleetv1.CreateInvitationRequest{
				NodeId: "node-1", ActorId: "actor", IdempotencyKey: "1234567890123456", TargetAgentId: &empty,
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
			_, err := client.RevokeAgent(ctx, &fleetv1.RevokeAgentRequest{
				AgentId: testAgentID, NodeId: "node-1",
			})
			return err
		}(),
		func() error {
			_, err := client.RevokeAgent(ctx, &fleetv1.RevokeAgentRequest{})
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
	if listFields.ByName("connectivity_status") != nil {
		t.Error("ListAgentsRequest includes proposed field connectivity_status outside the pinned G01.2 proto")
	}
	if listFields.ByName("health_status") != nil {
		t.Error("ListAgentsRequest includes proposed field health_status outside the pinned G01.2 proto")
	}
}

func TestListAgentsFiltersAndEnrichedView(t *testing.T) {
	store := &stubStore{}
	client := newBufConnClient(t, store, "fleet-core")
	ctx := context.Background()
	lastSeen := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	startedAt := time.Date(2026, 12, 22, 6, 0, 0, 0, time.UTC)
	store.pageResp = port.InstallationPage{
		Items: []domain.EnrollmentInstallation{
			{
				InstallationID:   testAgentID,
				EnrollmentID:     testEnrollmentID,
				NodeID:           "node-1",
				Status:           "ACTIVE",
				Connectivity:     "ONLINE",
				LastSeenAt:       &lastSeen,
				ConfigState:      "CONVERGED",
				ManagedBy:        "POLICY",
				OS:               "linux",
				OSVersion:        "Ubuntu 22.04 LTS",
				Env:              "prod",
				Hostname:         "edge-01",
				PrimaryIP:        "10.0.0.10",
				CollectorVersion: "0.4.0",
				StartedAt:        &startedAt,
				PolicyID:         "pol-1",
				PolicyName:       "Linux-Web",
			},
		},
	}

	search := "edge-01"
	osVal := "linux"
	envVal := "prod"
	conn := fleetv1.ConnectivityStatus_CONNECTIVITY_STATUS_ONLINE
	managed := fleetv1.ManagedByStatus_MANAGED_BY_STATUS_POLICY
	cfgState := fleetv1.ConfigState_CONFIG_STATE_CONVERGED
	resp, err := client.ListAgents(ctx, &fleetv1.ListAgentsRequest{
		Search:        &search,
		Connectivity:  &conn,
		ConfigState:   &cfgState,
		Os:            &osVal,
		Env:           &envVal,
		ManagedBy:     &managed,
		SearchNodeIds: []string{"node-1"},
	})
	if err != nil {
		t.Fatalf("ListAgents failed: %v", err)
	}
	if store.lastQuery.Search != "edge-01" || store.lastQuery.Connectivity != "ONLINE" ||
		store.lastQuery.ConfigState != "CONVERGED" ||
		store.lastQuery.OS != "linux" || store.lastQuery.Env != "prod" ||
		store.lastQuery.ManagedBy != "POLICY" || len(store.lastQuery.SearchNodeIDs) != 1 {
		t.Fatalf("unexpected InstallationListQuery: %+v", store.lastQuery)
	}
	if len(resp.Items) != 1 {
		t.Fatalf("expected 1 agent, got %d", len(resp.Items))
	}
	item := resp.Items[0]
	if item.GetConnectivity() != fleetv1.ConnectivityStatus_CONNECTIVITY_STATUS_ONLINE ||
		item.GetConfigState() != fleetv1.ConfigState_CONFIG_STATE_CONVERGED ||
		item.GetCollectorVersion() != "0.4.0" ||
		item.GetOsVersion() != "Ubuntu 22.04 LTS" ||
		item.GetPolicy().GetId() != "pol-1" ||
		item.GetPolicy().GetName() != "Linux-Web" ||
		!item.GetLastSeenAt().AsTime().Equal(lastSeen) ||
		!item.GetStartedAt().AsTime().Equal(startedAt) ||
		item.GetOs() != "linux" || item.GetEnv() != "prod" ||
		item.GetHostname() != "edge-01" || item.GetPrimaryIp() != "10.0.0.10" ||
		item.GetManagedBy() != fleetv1.ManagedByStatus_MANAGED_BY_STATUS_POLICY {
		t.Fatalf("unexpected enriched AgentView: %+v", item)
	}
}

func TestListInvitationsContract(t *testing.T) {
	store := &stubStore{}
	client := newBufConnClient(t, store, "fleet-core")
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	store.invPageResp = port.InvitationPage{
		Items: []domain.EnrollmentInvitationSummary{
			{
				InvitationID: "inv-1",
				NodeID:       "node-1",
				Status:       domain.InvitationPending,
				ExpiresAt:    now.Add(10 * time.Minute),
				CreatedBy:    "user-1",
				CreatedAt:    now,
			},
		},
		NextCursor: "inv-1",
	}

	st := fleetv1.EnrollmentOperationStatus_ENROLLMENT_OPERATION_STATUS_PENDING
	nodeID := "node-1"
	limit := uint32(10)
	resp, err := client.ListInvitations(ctx, &fleetv1.ListInvitationsRequest{
		Status: &st,
		NodeId: &nodeID,
		Limit:  &limit,
	})
	if err != nil {
		t.Fatalf("ListInvitations failed: %v", err)
	}
	if store.lastInvQuery.Status != "PENDING" || store.lastInvQuery.NodeID != "node-1" || store.lastInvQuery.Limit != 10 {
		t.Fatalf("unexpected InvitationListQuery: %+v", store.lastInvQuery)
	}
	if len(resp.Items) != 1 || resp.Items[0].InvitationId != "inv-1" || resp.GetNextCursor() != "inv-1" {
		t.Fatalf("unexpected ListInvitationsResponse: %+v", resp)
	}
	if resp.Items[0].Status != fleetv1.EnrollmentOperationStatus_ENROLLMENT_OPERATION_STATUS_PENDING {
		t.Fatalf("expected PENDING status, got %v", resp.Items[0].Status)
	}
	// Ensure InvitationSummary proto has no secret/token fields.
	invFields := (&fleetv1.InvitationSummary{}).ProtoReflect().Descriptor().Fields()
	if invFields.ByName("invitation_token") != nil || invFields.ByName("token_hash") != nil {
		t.Fatal("InvitationSummary must never expose invitation_token or token_hash")
	}

	target := testAgentID
	if _, err := client.ListInvitations(ctx, &fleetv1.ListInvitationsRequest{
		TargetAgentId: &target,
	}); err != nil {
		t.Fatalf("ListInvitations with target_agent_id failed: %v", err)
	}
	if store.lastInvQuery.TargetAgentID != testAgentID {
		t.Fatalf("expected TargetAgentID=%q, got %q", testAgentID, store.lastInvQuery.TargetAgentID)
	}

	badTarget := "INVALID-UUID"
	if _, err := client.ListInvitations(ctx, &fleetv1.ListInvitationsRequest{
		TargetAgentId: &badTarget,
	}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("expected InvalidArgument for malformed target_agent_id, got %v", status.Code(err))
	}
}

func TestCreateInvitationMapsActiveInvitationExistsErrorInfo(t *testing.T) {
	expires := time.Date(2026, 12, 23, 11, 30, 0, 0, time.UTC)
	store := &stubStore{
		createErr: &domain.ActiveInvitationExistsError{
			ExistingInvitationID: "inv_01JACTIVE",
			ExpiresAt:            expires,
		},
	}
	client := newBufConnClient(t, store, "fleet-core")
	_, err := client.CreateInvitation(context.Background(), &fleetv1.CreateInvitationRequest{
		NodeId:         "node-1",
		ActorId:        "operator-1",
		IdempotencyKey: "idempotency-key-new-1234",
	})
	st, ok := status.FromError(err)
	if !ok || st.Code() != codes.FailedPrecondition {
		t.Fatalf("expected FailedPrecondition, got %v", err)
	}
	var info *errdetails.ErrorInfo
	for _, d := range st.Details() {
		if ei, match := d.(*errdetails.ErrorInfo); match {
			info = ei
			break
		}
	}
	if info == nil {
		t.Fatalf("expected errdetails.ErrorInfo detail, got %v", st.Details())
	}
	if info.Reason != "ACTIVE_INVITATION_EXISTS" || info.Domain != "fleet.arimms.internal" {
		t.Fatalf("unexpected ErrorInfo header: %+v", info)
	}
	if info.Metadata["existing_invitation_id"] != "inv_01JACTIVE" || info.Metadata["expires_at"] != "2026-12-23T11:30:00.000Z" {
		t.Fatalf("unexpected ErrorInfo metadata: %+v", info.Metadata)
	}
}

func TestHandlerRejectsMissingTLSPrincipalWithoutInterceptor(t *testing.T) {
	store := &stubStore{}
	lifetimes := usecase.EnrollmentLifetimes{DefaultInviteTTL: time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: time.Hour}
	handler, err := NewHandler(Dependencies{
		Create:  usecase.CreateInvitationUseCase{Store: store, Lifetimes: lifetimes},
		Cancel:  usecase.CancelInvitationUseCase{Store: store, Lifetimes: lifetimes},
		Revoke:  usecase.RevokeAgentUseCase{Store: store},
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
