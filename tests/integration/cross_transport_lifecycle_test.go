//go:build integration

package integration_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
	identitygrpc "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/delivery/grpc"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	identitymongo "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/infrastructure/mongodb"
	fleetv1 "github.com/AR-IMMS/fleet-manager/internal/gen/fleet/v1"
	"github.com/AR-IMMS/fleet-manager/internal/platform/grpcapi"
	"github.com/AR-IMMS/fleet-manager/internal/platform/testutil/pki"
	"github.com/google/uuid"
	driver "go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
)

func createCrossTransportDatabase(t *testing.T, ctx context.Context) *driver.Database {
	t.Helper()
	uri := os.Getenv("FLEET_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("FLEET_TEST_MONGO_URI is not set; skipping MongoDB integration test")
	}
	client, err := driver.Connect(options.Client().ApplyURI(uri).SetConnectTimeout(10 * time.Second).SetServerSelectionTimeout(10 * time.Second))
	if err != nil {
		t.Fatalf("connect MongoDB: %v", err)
	}
	t.Cleanup(func() {
		_ = client.Disconnect(context.Background())
	})
	if err := client.Ping(ctx, readpref.Primary()); err != nil {
		t.Fatalf("ping MongoDB primary: %v", err)
	}
	db := client.Database("fleet_g012_" + strings.ReplaceAll(uuid.NewString(), "-", ""))
	t.Cleanup(func() {
		_ = db.Drop(context.Background())
	})
	if err := identitymongo.InitializeSchema(ctx, db); err != nil {
		t.Fatalf("initialize schema: %v", err)
	}
	return db
}

func TestCrossTransportRevokeAndEnrollmentIDConsistency(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	db := createCrossTransportDatabase(t, ctx)
	store, err := identitymongo.NewMongoEnrollmentStore(db, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("NewMongoEnrollmentStore: %v", err)
	}
	creds, err := identitymongo.NewMongoCredentialStore(db)
	if err != nil {
		t.Fatalf("NewMongoCredentialStore: %v", err)
	}
	lifetimes := usecase.EnrollmentLifetimes{
		DefaultInviteTTL: 15 * time.Minute,
		MaximumInviteTTL: time.Hour,
		RecoveryTTL:      time.Hour,
	}
	createUC := usecase.CreateInvitationUseCase{Store: store, Lifetimes: lifetimes}
	cancelUC := usecase.CancelInvitationUseCase{Store: store, Lifetimes: lifetimes}
	revokeUC := usecase.RevokeAgentUseCase{Store: store}
	queryUC := usecase.QueryEnrollmentUseCase{Reader: store, Lifetimes: lifetimes}
	exchangeUC := usecase.ExchangeInvitationUseCase{
		Store: store, Lifetimes: lifetimes, OpAMPEndpoint: "wss://fleet.example.test/v1/opamp",
	}
	summaryUC := usecase.GetInventorySummaryUseCase{Reader: store}

	handler, err := identitygrpc.NewHandler(identitygrpc.Dependencies{
		Create: createUC, Cancel: cancelUC, Revoke: revokeUC, Queries: queryUC, Summary: summaryUC,
	})
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	certs := pki.New(t)
	srv, err := grpcapi.NewServer(grpcapi.ServerOptions{
		ListenAddress: "127.0.0.1:0",
		TLSCertFile:   certs.Server.CertFile,
		TLSKeyFile:    certs.Server.KeyFile,
		ClientCAFile:  certs.ClientCAFile,
		AllowedCoreCN: "fleet-core",
	}, handler)
	if err != nil {
		t.Fatalf("grpcapi.NewServer: %v", err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })

	conn, err := grpc.NewClient(
		srv.Addr().String(),
		grpc.WithTransportCredentials(credentials.NewTLS(certs.Client(&certs.Core))),
	)
	if err != nil {
		t.Fatalf("grpc.NewClient: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	client := fleetv1.NewFleetServiceClient(conn)

	// 1. Create invitation via gRPC and redeem via Exchange.
	agentID := uuid.NewString()
	const nodeID = "node-cross-transport-1"
	createResp, err := client.CreateInvitation(ctx, &fleetv1.CreateInvitationRequest{
		NodeId:         nodeID,
		ActorId:        "core-admin",
		IdempotencyKey: "idem-cross-transport-1",
	})
	if err != nil {
		t.Fatalf("gRPC CreateInvitation: %v", err)
	}
	enrolled, err := exchangeUC.Execute(ctx, usecase.ExchangeInvitationCommand{
		AttemptID:       "attempt-1",
		AgentID:         agentID,
		InvitationToken: createResp.GetInvitationToken(),
		RecoveryProof:   "proof-012345678901234567890123456789",
	})
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if !domain.IsValidUUIDv4(enrolled.EnrollmentID) || enrolled.EnrollmentID == enrolled.CredentialID {
		t.Fatalf("expected distinct UUIDv4 EnrollmentID, got %+v", enrolled)
	}

	// 2. Verify agent reads and v2 outbox event agree on EnrollmentID.
	agentResp, err := client.GetAgent(ctx, &fleetv1.GetAgentRequest{AgentId: agentID})
	if err != nil || agentResp.GetAgent().GetEnrollmentId() != enrolled.EnrollmentID {
		t.Fatalf("GetAgent mismatch: resp=%+v err=%v", agentResp, err)
	}
	byNodeResp, err := client.GetActiveAgentByNode(ctx, &fleetv1.GetActiveAgentByNodeRequest{NodeId: nodeID})
	if err != nil || byNodeResp.GetAgent().GetEnrollmentId() != enrolled.EnrollmentID {
		t.Fatalf("GetActiveAgentByNode mismatch: resp=%+v err=%v", byNodeResp, err)
	}
	unpublished, err := store.ListUnpublishedEnrollments(ctx, 10)
	if err != nil || len(unpublished) != 1 || unpublished[0].SchemaVersion != 2 || unpublished[0].Data.FleetBindingID != enrolled.EnrollmentID {
		t.Fatalf("unpublished enrollment v2 event mismatch: events=%+v err=%v", unpublished, err)
	}
	if err := store.MarkEnrollmentEventPublished(ctx, enrolled.EnrollmentID, time.Now().UTC()); err != nil {
		t.Fatalf("MarkEnrollmentEventPublished: %v", err)
	}

	// 3. Seed an extra pending invitation, then RevokeAgent via gRPC (and replay).
	pendingExtra, err := client.CreateInvitation(ctx, &fleetv1.CreateInvitationRequest{
		NodeId: nodeID, ActorId: "core-admin", IdempotencyKey: "idem-cross-transport-pending",
	})
	if err != nil {
		t.Fatalf("gRPC CreateInvitation (extra pending): %v", err)
	}
	if _, err := client.RevokeAgent(ctx, &fleetv1.RevokeAgentRequest{
		AgentId: agentID, EnrollmentId: enrolled.EnrollmentID, NodeId: nodeID, Reason: "MANUAL_UNLINK",
	}); err != nil {
		t.Fatalf("gRPC RevokeAgent: %v", err)
	}
	if _, err := creds.VerifyOTLP(ctx, enrolled.OTLPCredential.Token); err == nil {
		t.Fatal("expected revoked OTLP credential to fail after RevokeAgent")
	}
	if _, err := client.GetActiveAgentByNode(ctx, &fleetv1.GetActiveAgentByNodeRequest{NodeId: nodeID}); status.Code(err) != codes.NotFound {
		t.Fatalf("expected NotFound after RevokeAgent, got %v", err)
	}
	if _, err := exchangeUC.Execute(ctx, usecase.ExchangeInvitationCommand{
		AttemptID: "attempt-cancelled-pending", AgentID: uuid.NewString(),
		InvitationToken: pendingExtra.GetInvitationToken(), RecoveryProof: "proof-cancelled-012345678901234567890",
	}); err == nil {
		t.Fatal("cancelled pending invitation should be rejected after RevokeAgent")
	}

	// 3b. Pending-only RevokeAgent with empty agent_id/enrollment_id cancels pending invitations cleanly.
	const pendingNodeID = "node-cross-transport-pending-only"
	pendingOnlyInv, err := client.CreateInvitation(ctx, &fleetv1.CreateInvitationRequest{
		NodeId: pendingNodeID, ActorId: "core-admin", IdempotencyKey: "idem-cross-pending-only",
	})
	if err != nil {
		t.Fatalf("gRPC CreateInvitation (pending-only): %v", err)
	}
	if _, err := client.RevokeAgent(ctx, &fleetv1.RevokeAgentRequest{
		NodeId: pendingNodeID, Reason: "ASSET_RETIRED",
	}); err != nil {
		t.Fatalf("gRPC RevokeAgent (pending-only): %v", err)
	}
	if _, err := client.CancelInvitation(ctx, &fleetv1.CancelInvitationRequest{
		InvitationId: pendingOnlyInv.GetInvitationId(),
	}); err != nil {
		t.Fatalf("idempotent CancelInvitation after RevokeAgent failed: %v", err)
	}

	// 4. Ordinary invite cannot reuse existing agentID; cross-Node targeted invite conflicts; wrong target & wrong proof fail.
	ordinaryAfterUnlink, err := client.CreateInvitation(ctx, &fleetv1.CreateInvitationRequest{
		NodeId:         nodeID,
		ActorId:        "core-admin",
		IdempotencyKey: "idem-ord-reuse-1234",
	})
	if err != nil {
		t.Fatalf("gRPC ordinary invite: %v", err)
	}
	if _, err := exchangeUC.Execute(ctx, usecase.ExchangeInvitationCommand{
		AttemptID: "attempt-ord-reuse", AgentID: agentID,
		InvitationToken: ordinaryAfterUnlink.GetInvitationToken(),
		RecoveryProof:   "proof-ord-012345678901234567890123456789",
	}); err == nil {
		t.Fatal("ordinary invitation reused existing agent_id")
	}
	crossTarget := agentID
	if _, err := client.CreateInvitation(ctx, &fleetv1.CreateInvitationRequest{
		NodeId:         "node-other",
		ActorId:        "core-admin",
		IdempotencyKey: "idem-cross-node-1234",
		TargetAgentId:  &crossTarget,
	}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("cross-Node targeted invite expected FailedPrecondition, got %v", err)
	}

	target := agentID
	reEnrollInvite, err := client.CreateInvitation(ctx, &fleetv1.CreateInvitationRequest{
		NodeId:         nodeID,
		ActorId:        "core-admin",
		IdempotencyKey: "idem-cross-transport-2",
		TargetAgentId:  &target,
	})
	if err != nil {
		t.Fatalf("gRPC targeted CreateInvitation: %v", err)
	}
	// Lost-response replay over gRPC preserves target_agent_id and original invitation.
	replayTargetInvite, err := client.CreateInvitation(ctx, &fleetv1.CreateInvitationRequest{
		NodeId:         nodeID,
		ActorId:        "core-admin",
		IdempotencyKey: "idem-cross-transport-2",
		TargetAgentId:  &target,
	})
	if err != nil || replayTargetInvite.GetInvitationId() != reEnrollInvite.GetInvitationId() || replayTargetInvite.GetInvitationToken() != reEnrollInvite.GetInvitationToken() {
		t.Fatalf("gRPC targeted replay mismatch: err=%v first=%+v replay=%+v", err, reEnrollInvite, replayTargetInvite)
	}
	// Wrong agent presenting targeted token must fail.
	if _, err := exchangeUC.Execute(ctx, usecase.ExchangeInvitationCommand{
		AttemptID: "attempt-wrong-target", AgentID: uuid.NewString(),
		InvitationToken: reEnrollInvite.GetInvitationToken(),
		RecoveryProof:   "proof-wrong-target-0123456789012345678901",
	}); err == nil {
		t.Fatal("wrong agent redeemed targeted invitation")
	}
	reEnrolled, err := exchangeUC.Execute(ctx, usecase.ExchangeInvitationCommand{
		AttemptID:       "attempt-2",
		AgentID:         agentID,
		InvitationToken: reEnrollInvite.GetInvitationToken(),
		RecoveryProof:   "proof-second-012345678901234567890123",
	})
	if err != nil || reEnrolled.EnrollmentID == enrolled.EnrollmentID {
		t.Fatalf("targeted re-enroll failed or reused enrollment ID: err=%v first=%s second=%s", err, enrolled.EnrollmentID, reEnrolled.EnrollmentID)
	}
	if _, err := (usecase.RecoverEnrollmentUseCase{Store: store, Lifetimes: lifetimes}).Execute(
		ctx, "attempt-2", agentID, "invalid-recovery-proof-01234567890123456789",
	); err == nil {
		t.Fatal("invalid recovery proof succeeded")
	}

	agentAfter, err := client.GetAgent(ctx, &fleetv1.GetAgentRequest{AgentId: agentID})
	if err != nil || agentAfter.GetAgent().GetEnrollmentId() != reEnrolled.EnrollmentID {
		t.Fatalf("agent should reflect new generation: %+v err=%v", agentAfter, err)
	}
	// Historical RevokeAgent replay for first EnrollmentID must succeed idempotently without revoking new enrollment.
	if _, err := client.RevokeAgent(ctx, &fleetv1.RevokeAgentRequest{
		AgentId: agentID, EnrollmentId: enrolled.EnrollmentID, NodeId: nodeID, Reason: "MANUAL_UNLINK",
	}); err != nil {
		t.Fatalf("historical RevokeAgent replay failed: %v", err)
	}
	if _, err := creds.Verify(ctx, reEnrolled.Credential); err != nil {
		t.Fatalf("historical RevokeAgent replay revoked newer generation: %v", err)
	}
}
