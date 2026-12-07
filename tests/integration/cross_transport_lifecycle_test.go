//go:build integration

package integration_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
	identitygrpc "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/delivery/grpc"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	identitymongo "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/infrastructure/mongodb"
	fleetv1 "github.com/AR-IMMS/fleet-manager/internal/gen/fleet/v1"
	"github.com/AR-IMMS/fleet-manager/internal/platform/grpcapi"
	"github.com/AR-IMMS/fleet-manager/internal/platform/testutil/pki"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/v2/bson"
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

func TestCrossTransportGateReplayAndEnrollmentIDConsistency(t *testing.T) {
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
	gateUC := usecase.ManageEnrollmentGateUseCase{Store: store, Lifetimes: lifetimes}
	queryUC := usecase.QueryEnrollmentUseCase{Reader: store, Lifetimes: lifetimes}
	exchangeUC := usecase.ExchangeInvitationUseCase{
		Store: store, Lifetimes: lifetimes, OpAMPEndpoint: "wss://fleet.example.test/v1/opamp",
	}
	unlinkUC := usecase.UnlinkInstallationUseCase{Store: store}
	outbox := identitymongo.NewMongoEnrollmentOutbox(db)

	handler, err := identitygrpc.NewHandler(identitygrpc.Dependencies{
		Create: createUC, Cancel: cancelUC, Gate: gateUC, Queries: queryUC,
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
		OperationId:    "op-create-1",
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

	// 2. Verify status, agent reads, list, and v2 outbox event agree on EnrollmentID.
	opResp, err := client.GetEnrollmentOperation(ctx, &fleetv1.GetEnrollmentOperationRequest{OperationId: "op-create-1"})
	if err != nil {
		t.Fatalf("gRPC GetEnrollmentOperation: %v", err)
	}
	if opResp.GetOperation().GetAgentId() != agentID || opResp.GetOperation().GetEnrollmentId() != enrolled.EnrollmentID {
		t.Fatalf("status mismatch: got=%+v want=%s", opResp.GetOperation(), enrolled.EnrollmentID)
	}
	agentResp, err := client.GetAgent(ctx, &fleetv1.GetAgentRequest{AgentId: agentID})
	if err != nil || agentResp.GetAgent().GetEnrollmentId() != enrolled.EnrollmentID {
		t.Fatalf("GetAgent mismatch: resp=%+v err=%v", agentResp, err)
	}
	byNodeResp, err := client.GetActiveAgentByNode(ctx, &fleetv1.GetActiveAgentByNodeRequest{NodeId: nodeID})
	if err != nil || byNodeResp.GetAgent().GetEnrollmentId() != enrolled.EnrollmentID {
		t.Fatalf("GetActiveAgentByNode mismatch: resp=%+v err=%v", byNodeResp, err)
	}
	event, err := outbox.Claim(ctx, time.Now().UTC().Add(time.Second), time.Minute, "test-worker")
	if err != nil || event == nil || event.SchemaVersion != 2 || event.Data.FleetBindingID != enrolled.EnrollmentID {
		t.Fatalf("outbox v2 event mismatch: event=%+v err=%v", event, err)
	}

	// 3. Close via gRPC, replay via shared gate usecase (used by Restate), single history doc.
	grpcClose, err := client.CloseEnrollmentGate(ctx, &fleetv1.CloseEnrollmentGateRequest{
		NodeId: nodeID, OperationId: "gate-op-1",
	})
	if err != nil {
		t.Fatalf("gRPC CloseEnrollmentGate: %v", err)
	}
	if grpcClose.GetActiveEnrollment().GetAgentId() != agentID || grpcClose.GetActiveEnrollment().GetEnrollmentId() != enrolled.EnrollmentID {
		t.Fatalf("gRPC close snapshot mismatch: %+v", grpcClose)
	}
	restateReplay, err := gateUC.Close(ctx, nodeID, "gate-op-1")
	if err != nil {
		t.Fatalf("Restate/usecase close replay: %v", err)
	}
	if restateReplay.Version != grpcClose.GateVersion || restateReplay.ActiveBindingID != grpcClose.GetActiveEnrollment().GetEnrollmentId() {
		t.Fatalf("cross-transport replay mismatch: grpc=%+v replay=%+v", grpcClose, restateReplay)
	}
	opCount, err := db.Collection("identity_enrollment_gate_operations").CountDocuments(ctx, bson.M{"_id": "gate-op-1"})
	if err != nil || opCount != 1 {
		t.Fatalf("expected 1 gate history document, got %d (err=%v)", opCount, err)
	}

	// 4. Execute unlink, complete gate, targeted re-enroll, and verify historical operation & stale unlink safety.
	if err := unlinkUC.Execute(ctx, port.UnlinkInstallationCommand{
		NodeID: nodeID, OperationID: "gate-op-1", AgentID: agentID,
		ExpectedBindingID: enrolled.EnrollmentID, GateVersion: grpcClose.GateVersion,
	}); err != nil {
		t.Fatalf("UnlinkInstallation: %v", err)
	}
	if _, err := creds.VerifyOTLP(ctx, enrolled.OTLPCredential.Token); err == nil {
		t.Fatal("expected revoked OTLP credential to fail after unlink")
	}
	if _, err := client.CompleteEnrollmentGate(ctx, &fleetv1.CompleteEnrollmentGateRequest{
		NodeId: nodeID, OperationId: "gate-op-1", GateVersion: grpcClose.GateVersion, State: fleetv1.GateState_GATE_STATE_OPEN,
	}); err != nil {
		t.Fatalf("gRPC CompleteEnrollmentGate: %v", err)
	}

	// Inverse: close via usecase first, then replay via gRPC.
	directClose, err := gateUC.Close(ctx, nodeID, "gate-op-2")
	if err != nil {
		t.Fatalf("direct close: %v", err)
	}
	grpcReplay, err := client.CloseEnrollmentGate(ctx, &fleetv1.CloseEnrollmentGateRequest{
		NodeId: nodeID, OperationId: "gate-op-2",
	})
	if err != nil || grpcReplay.GateVersion != directClose.Version || grpcReplay.ActiveEnrollment != nil {
		t.Fatalf("inverse cross-transport close replay mismatch: direct=%+v grpc=%+v err=%v", directClose, grpcReplay, err)
	}
	if err := gateUC.Complete(ctx, nodeID, "gate-op-2", directClose.Version, domain.EnrollmentGateOpen); err != nil {
		t.Fatalf("complete inverse close: %v", err)
	}

	// 4b. Ordinary invite cannot reuse existing agentID; cross-Node targeted invite conflicts; wrong target & wrong proof fail.
	ordinaryAfterUnlink, err := client.CreateInvitation(ctx, &fleetv1.CreateInvitationRequest{
		OperationId:    "op-ord-reuse",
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
		OperationId:    "op-cross-node",
		NodeId:         "node-other",
		ActorId:        "core-admin",
		IdempotencyKey: "idem-cross-node-1234",
		TargetAgentId:  &crossTarget,
	}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("cross-Node targeted invite expected FailedPrecondition, got %v", err)
	}

	target := agentID
	reEnrollInvite, err := client.CreateInvitation(ctx, &fleetv1.CreateInvitationRequest{
		OperationId:    "op-create-2",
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
		OperationId:    "op-create-2",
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

	// Stale first operation must keep its original EnrollmentID while GetAgent reflects the new generation.
	firstStatusAfter, err := client.GetEnrollmentOperation(ctx, &fleetv1.GetEnrollmentOperationRequest{OperationId: "op-create-1"})
	if err != nil || firstStatusAfter.GetOperation().GetEnrollmentId() != enrolled.EnrollmentID {
		t.Fatalf("historical op changed enrollment ID: %+v err=%v", firstStatusAfter, err)
	}
	agentAfter, err := client.GetAgent(ctx, &fleetv1.GetAgentRequest{AgentId: agentID})
	if err != nil || agentAfter.GetAgent().GetEnrollmentId() != reEnrolled.EnrollmentID {
		t.Fatalf("agent should reflect new generation: %+v err=%v", agentAfter, err)
	}
	// Historical unlink replay must succeed as idempotent no-op without revoking new enrollment.
	if err := unlinkUC.Execute(ctx, port.UnlinkInstallationCommand{
		NodeID: nodeID, OperationID: "gate-op-1", AgentID: agentID,
		ExpectedBindingID: enrolled.EnrollmentID, GateVersion: grpcClose.GateVersion,
	}); err != nil {
		t.Fatalf("historical unlink replay failed: %v", err)
	}
	if _, err := creds.Verify(ctx, reEnrolled.Credential); err != nil {
		t.Fatalf("historical unlink replay revoked newer generation: %v", err)
	}
}
