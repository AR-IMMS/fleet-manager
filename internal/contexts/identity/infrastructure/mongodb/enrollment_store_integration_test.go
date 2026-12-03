//go:build integration

package mongodb

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	driver "go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func sameOTLPCredential(left, right *domain.OTLPCredential) bool {
	if left == nil || right == nil || left.ID != right.ID || left.Token != right.Token || left.Scope != right.Scope {
		return false
	}
	if left.ExpiresAt == nil || right.ExpiresAt == nil {
		return left.ExpiresAt == nil && right.ExpiresAt == nil
	}
	return left.ExpiresAt.UnixMilli() == right.ExpiresAt.UnixMilli()
}

func TestExpiredInvitationExchangeReturnsExpiredError(t *testing.T) {
	ctx, database := newMigrationTestDatabase(t)
	if err := Migrate(ctx, database); err != nil {
		t.Fatal("apply enrollment schema migration", err)
	}
	if err := EnsureIndexes(ctx, database); err != nil {
		t.Fatal("reconcile enrollment indexes", err)
	}
	store, err := NewMongoEnrollmentStore(database, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal("create enrollment store", err)
	}
	useCases := newTestEnrollmentUseCases(store, nil, usecase.EnrollmentLifetimes{DefaultInviteTTL: time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: 24 * time.Hour}, "wss://fleet.example.test/v1/opamp")
	invitation, err := useCases.Create.Execute(ctx, usecase.CreateInvitationCommand{
		OperationID: "operation-expired-invitation", CorePrincipalID: "core-service",
		IdempotencyKey: "idempotency-expired-invitation", ActorID: "core-service", NodeID: "node-expired-invitation",
	})
	if err != nil {
		t.Fatal("create invitation", err)
	}
	store.clock = func() time.Time { return invitation.ExpiresAt.Add(time.Second) }
	_, err = useCases.Exchange.Execute(ctx, usecase.ExchangeInvitationCommand{
		AttemptID: "attempt-expired-invitation", AgentID: "agent-expired-invitation",
		InvitationToken: invitation.Secret,
		RecoveryProof:   "recovery-proof-expired-invitation-012345678901234567890123",
	})
	if !errors.Is(err, domain.ErrInvitationExpired) {
		t.Fatalf("expired invitation should return the expired error, got %v", err)
	}
}

func TestInvitationIdempotencyUsesCorePrincipalNotForwardedActor(t *testing.T) {
	ctx, database := newMigrationTestDatabase(t)
	if err := Migrate(ctx, database); err != nil {
		t.Fatal("apply identity schema migration", err)
	}
	legacyIndex := "actor_id_1_idempotency_hash_1"
	if _, err := database.Collection(invitationsCollectionName).Indexes().CreateOne(ctx, driver.IndexModel{
		Keys:    bson.D{{Key: "actor_id", Value: 1}, {Key: "idempotency_hash", Value: 1}},
		Options: options.Index().SetName(legacyIndex).SetUnique(true),
	}); err != nil {
		t.Fatal("create legacy actor-scoped idempotency index", err)
	}
	if err := EnsureIndexes(ctx, database); err != nil {
		t.Fatal("reconcile identity indexes", err)
	}
	assertIndexNames(t, ctx, database.Collection(invitationsCollectionName), []string{
		"_id_", "core_principal_id_1_idempotency_hash_1", "invitation_id_1", "operation_id_1", "token_hash_1",
	})
	store, err := NewMongoEnrollmentStore(database, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal("create enrollment store", err)
	}
	useCases := newTestEnrollmentUseCases(store, nil, usecase.EnrollmentLifetimes{DefaultInviteTTL: 10 * time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: 24 * time.Hour}, "wss://fleet.example.test/v1/opamp")
	create := func(principal, actor, operationID, nodeID string) (usecase.InvitationResult, error) {
		return useCases.Create.Execute(ctx, usecase.CreateInvitationCommand{
			OperationID: operationID, CorePrincipalID: principal, IdempotencyKey: "shared-core-idempotency-key-12345",
			ActorID: actor, NodeID: nodeID,
		})
	}
	first, err := create("core-service-a", "human-a", "operation-core-a", "node-core-a")
	if err != nil {
		t.Fatal("create first invitation", err)
	}
	actorChanged, err := create("core-service-a", "human-b", "operation-core-a", "node-core-a")
	if err != nil || !actorChanged.Replayed || actorChanged.Secret != first.Secret {
		t.Fatalf("same Core principal/key with changed forwarded actor must replay original: replay=%+v err=%v", actorChanged, err)
	}
	otherPrincipal, err := create("core-service-b", "human-a", "operation-core-b", "node-core-b")
	if err != nil || otherPrincipal.Replayed || otherPrincipal.Secret == first.Secret {
		t.Fatalf("same key under another authenticated Core identity must be independent: result=%+v err=%v", otherPrincipal, err)
	}
	var firstRecord invitationRecord
	if err := database.Collection(invitationsCollectionName).FindOne(ctx, bson.M{"operation_id": "operation-core-a"}).Decode(&firstRecord); err != nil {
		t.Fatal("read first invitation record", err)
	}
	var otherPrincipalRecord invitationRecord
	if err := database.Collection(invitationsCollectionName).FindOne(ctx, bson.M{"operation_id": "operation-core-b"}).Decode(&otherPrincipalRecord); err != nil {
		t.Fatal("read other principal invitation record", err)
	}
	if firstRecord.ActorID != "human-a" {
		t.Fatalf("replay must not overwrite original audit actor: got %q", firstRecord.ActorID)
	}
	if firstRecord.CorePrincipalID == otherPrincipalRecord.CorePrincipalID || otherPrincipalRecord.ActorID != firstRecord.ActorID {
		t.Fatalf("same actor/key invitations should persist under separate Core principals: first=%+v other=%+v", firstRecord, otherPrincipalRecord)
	}
}

func TestEnrollmentExchangeRecoveryAndGateSerialization(t *testing.T) {
	ctx, database := newMigrationTestDatabase(t)
	if err := Migrate(ctx, database); err != nil {
		t.Fatal("apply enrollment schema migration", err)
	}
	if err := EnsureIndexes(ctx, database); err != nil {
		t.Fatal("reconcile enrollment indexes", err)
	}
	key := []byte("0123456789abcdef0123456789abcdef")
	store, err := NewMongoEnrollmentStore(database, key)
	if err != nil {
		t.Fatal("create enrollment store", err)
	}
	if err := store.VerifyTransactionSupport(ctx); err != nil {
		t.Fatal("verify transaction support", err)
	}
	useCases := newTestEnrollmentUseCases(store, nil, usecase.EnrollmentLifetimes{DefaultInviteTTL: 10 * time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: 24 * time.Hour}, "wss://fleet.example.test/v1/opamp")
	invitation, err := useCases.Create.Execute(ctx, usecase.CreateInvitationCommand{
		OperationID: "operation-enrollment-1", CorePrincipalID: "core-service", IdempotencyKey: "idempotency-enrollment-1", // gitleaks:allow - synthetic test fixture
		ActorID: "core-service", NodeID: "node-enrollment-1",
	})
	if err != nil {
		t.Fatal("create enrollment invitation", err)
	}
	command := usecase.ExchangeInvitationCommand{
		AttemptID: "attempt-enrollment-1", AgentID: "agent-enrollment-1",
		InvitationToken: invitation.Secret, RecoveryProof: "recovery-proof-enrollment-1-012345678901234567890",
	}
	first, err := useCases.Exchange.Execute(ctx, command)
	if err != nil {
		t.Fatal("exchange invitation", err)
	}
	command.RecoveryProof = "recovery-proof-enrollment-1-012345678901234567890"
	replayed, err := useCases.Exchange.Execute(ctx, command)
	if err != nil {
		t.Fatal("replay exchange", err)
	}
	if first.CredentialID != replayed.CredentialID || first.Credential != replayed.Credential || first.NodeID != replayed.NodeID {
		t.Fatal("same attempt must recover its exact original response")
	}
	if !sameOTLPCredential(first.OTLPCredential, replayed.OTLPCredential) {
		t.Fatal("same attempt must replay its separate OTLP credential")
	}
	if _, err := useCases.Exchange.Execute(ctx, usecase.ExchangeInvitationCommand{
		AttemptID: "attempt-enrollment-replay", AgentID: command.AgentID, InvitationToken: invitation.Secret,
		RecoveryProof: "replay-proof-enrollment-1-012345678901234567890123",
	}); !errors.Is(err, domain.ErrInvitationRejected) {
		t.Fatalf("a new attempt must not replay a consumed invitation, got %v", err)
	}
	if _, err := store.credentials.VerifyOTLP(ctx, first.Credential); !errors.Is(err, domain.ErrCredentialRejected) {
		t.Fatalf("OpAMP token accepted for OTLP: %v", err)
	}
	identity, err := store.credentials.VerifyOTLP(ctx, first.OTLPCredential.Token)
	if err != nil || identity.AgentID != command.AgentID || identity.Scope != "otlp.write" || identity.ExpiresAt == nil || !identity.ExpiresAt.After(time.Now()) {
		t.Fatalf("OTLP credential verification identity=%+v err=%v", identity, err)
	}
	if _, err := database.Collection(collectionName).UpdateOne(ctx, bson.M{"credential_id": first.OTLPCredential.ID}, bson.M{"$set": bson.M{"expires_at": time.Now().Add(-time.Second)}}); err != nil {
		t.Fatal("expire OTLP credential fixture", err)
	}
	if _, err := store.credentials.VerifyOTLP(ctx, first.OTLPCredential.Token); !errors.Is(err, domain.ErrCredentialRejected) {
		t.Fatalf("expired OTLP credential error=%v", err)
	}
	if _, err := store.credentials.Verify(ctx, first.OTLPCredential.Token); !errors.Is(err, domain.ErrCredentialRejected) {
		t.Fatalf("OTLP token accepted for OpAMP: %v", err)
	}

	if _, err := useCases.Recover.Execute(ctx, command.AttemptID, command.AgentID, command.RecoveryProof); !errors.Is(err, domain.ErrEnrollmentRecoveryRejected) {
		t.Fatalf("expired credential recovery must be rejected: %v", err)
	}
	if _, err := useCases.Exchange.Execute(ctx, command); !errors.Is(err, domain.ErrEnrollmentRecoveryRejected) {
		t.Fatalf("expired credential replay must be rejected: %v", err)
	}
	if _, err := database.Collection(collectionName).UpdateOne(ctx, bson.M{"credential_id": first.OTLPCredential.ID}, bson.M{"$set": bson.M{"expires_at": first.OTLPCredential.ExpiresAt}}); err != nil {
		t.Fatal("restore OTLP expiry for restart recovery fixture", err)
	}

	// A newly constructed adapter simulates process restart and must recover
	// the same result from encrypted durable state.
	restartedStore, err := NewMongoEnrollmentStore(database, key)
	if err != nil {
		t.Fatal("recreate enrollment store", err)
	}
	restarted := useCases
	restarted.Recover.Store = restartedStore
	restarted.Queries.Reader = restartedStore

	recovered, err := restarted.Recover.Execute(
		ctx,
		command.AttemptID,
		command.AgentID,
		command.RecoveryProof,
	)

	if err != nil {
		t.Fatal("recover exchange after restart", err)
	}
	if recovered.Credential != first.Credential || recovered.CredentialID != first.CredentialID {
		t.Fatal("recovery after restart must return the original credential")
	}
	if !sameOTLPCredential(recovered.OTLPCredential, first.OTLPCredential) {
		t.Fatal("recovery after restart must return the original OTLP credential")
	}
	status, err := useCases.Queries.GetStatus(ctx, invitation.OperationID)
	if err != nil {
		t.Fatal("read secret-free enrollment status", err)
	}
	if status.Status != "EXCHANGED" || status.AgentID != command.AgentID || status.CredentialID != first.CredentialID || status.InvitationID != invitation.InvitationID {
		t.Fatalf("Core status does not reflect enrolled identity: %+v", status)
	}
	if status.CredentialID == first.Credential {
		t.Fatal("Core enrollment status must never expose the credential secret")
	}
	restartedStore.clock = func() time.Time { return time.Now().Add(25 * time.Hour) }
	if _, err := restarted.Recover.Execute(ctx, command.AttemptID, command.AgentID, command.RecoveryProof); !errors.Is(err, domain.ErrEnrollmentRecoveryRejected) {
		t.Fatalf("recovery must fail after escrow expiry, got %v", err)
	}
	status, err = restarted.Queries.GetStatus(ctx, invitation.OperationID)
	if err != nil || status.Status != "EXCHANGED" {
		t.Fatalf("secret-free enrollment status should survive escrow expiry: status=%+v err=%v", status, err)
	}
	var persistedInvitation bson.M
	if err := database.Collection(invitationsCollectionName).FindOne(ctx, bson.M{"operation_id": invitation.OperationID}).Decode(&persistedInvitation); err != nil {
		t.Fatal("read invitation record", err)
	}
	if strings.Contains(string(mustBSON(t, persistedInvitation)), invitation.Secret) {
		t.Fatal("raw invitation secret must not appear in its Mongo record")
	}
	if escrowCount, err := database.Collection(invitationEscrowName).CountDocuments(ctx, bson.M{"_id": invitation.InvitationID}); err != nil || escrowCount != 0 {
		t.Fatalf("redeemed invitation secret escrow should be deleted: count=%d err=%v", escrowCount, err)
	}
	var persistedAttempt bson.M
	if err := database.Collection(attemptsCollectionName).FindOne(ctx, bson.M{"attempt_id": command.AttemptID}).Decode(&persistedAttempt); err != nil {
		t.Fatal("read attempt record", err)
	}
	if strings.Contains(string(mustBSON(t, persistedAttempt)), first.Credential) {
		t.Fatal("raw Fleet credential must not appear in its Mongo record")
	}
	if strings.Contains(string(mustBSON(t, persistedAttempt)), first.OTLPCredential.Token) {
		t.Fatal("raw OTLP credential must not appear in its Mongo record")
	}
	secondInvitation, err := useCases.Create.Execute(ctx, usecase.CreateInvitationCommand{
		OperationID: "operation-second-agent", CorePrincipalID: "core-service", IdempotencyKey: "idempotency-second-agent",
		ActorID: "core-service", NodeID: "node-enrollment-1",
	})
	if err != nil {
		t.Fatal("create second invitation for Node policy test", err)
	}
	if _, err := useCases.Exchange.Execute(ctx, usecase.ExchangeInvitationCommand{
		AttemptID: "attempt-second-agent", AgentID: "agent-second", InvitationToken: secondInvitation.Secret,
		RecoveryProof: "recovery-proof-second-agent-012345678901234567890123456789",
	}); !errors.Is(err, domain.ErrEnrollmentConflict) {
		t.Fatalf("Node already bound to another Agent should conflict, got %v", err)
	}

	gate, err := useCases.Gate.Change(ctx, port.ChangeEnrollmentGateCommand{
		OperationID: "gate-close-enrollment-1", NodeID: "node-enrollment-1", Status: domain.EnrollmentGateClosed,
	})
	if err != nil {
		t.Fatal("close enrollment gate", err)
	}
	if gate.Status != domain.EnrollmentGateClosed || len(gate.BoundAgentIDs) != 1 || gate.BoundAgentIDs[0] != command.AgentID {
		t.Fatalf("gate response lost enrolled binding: %+v", gate)
	}
	gateReplay, err := useCases.Gate.Change(ctx, port.ChangeEnrollmentGateCommand{
		OperationID: "gate-close-enrollment-1", NodeID: "node-enrollment-1", Status: domain.EnrollmentGateClosed,
	})
	if err != nil || gateReplay.Version != gate.Version {
		t.Fatalf("gate operation retry should return its original version: replay=%+v err=%v", gateReplay, err)
	}
	if _, err := useCases.Gate.Change(ctx, port.ChangeEnrollmentGateCommand{
		OperationID: "gate-close-enrollment-1", NodeID: "node-enrollment-1", Status: domain.EnrollmentGateOpen,
	}); !errors.Is(err, domain.ErrEnrollmentConflict) {
		t.Fatalf("changed request for same gate operation should conflict, got %v", err)
	}
	if _, err := useCases.Create.Execute(ctx, usecase.CreateInvitationCommand{
		OperationID: "operation-after-close", CorePrincipalID: "core-service", IdempotencyKey: "idempotency-after-close",
		ActorID: "core-service", NodeID: "node-enrollment-1",
	}); !errors.Is(err, domain.ErrInvitationRejected) {
		t.Fatalf("closed gate should reject new invitations, got %v", err)
	}
}

func mustBSON(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := bson.Marshal(value)
	if err != nil {
		t.Fatal("marshal BSON for secret scan", err)
	}
	return encoded
}

// testEnrollmentUseCases groups capabilities for cross-operation integration tests.
type testEnrollmentUseCases struct {
	Create   usecase.CreateInvitationUseCase
	Cancel   usecase.CancelInvitationUseCase
	Exchange usecase.ExchangeInvitationUseCase
	Recover  usecase.RecoverEnrollmentUseCase
	Gate     usecase.ManageEnrollmentGateUseCase
	Queries  usecase.QueryEnrollmentUseCase
	Revoke   usecase.RevokeAgentCredentialsUseCase
}

func newTestEnrollmentUseCases(store *MongoEnrollmentStore, revoker port.CredentialRevoker, lifetimes usecase.EnrollmentLifetimes, endpoint string) testEnrollmentUseCases {
	return testEnrollmentUseCases{
		Create:   usecase.CreateInvitationUseCase{Store: store, Lifetimes: lifetimes},
		Cancel:   usecase.CancelInvitationUseCase{Store: store, Lifetimes: lifetimes},
		Exchange: usecase.ExchangeInvitationUseCase{Store: store, Lifetimes: lifetimes, OpAMPEndpoint: endpoint},
		Recover:  usecase.RecoverEnrollmentUseCase{Store: store, Lifetimes: lifetimes},
		Gate:     usecase.ManageEnrollmentGateUseCase{Store: store, Lifetimes: lifetimes},
		Queries:  usecase.QueryEnrollmentUseCase{Reader: store, Lifetimes: lifetimes},
		Revoke:   usecase.RevokeAgentCredentialsUseCase{Revoker: revoker},
	}
}
