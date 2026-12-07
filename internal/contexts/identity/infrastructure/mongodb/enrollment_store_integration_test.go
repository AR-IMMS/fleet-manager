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
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/v2/bson"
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
	if err := InitializeSchema(ctx, database); err != nil {
		t.Fatal("initialize enrollment schema", err)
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
		AttemptID: "attempt-expired-invitation", AgentID: uuid.NewString(),
		InvitationToken: invitation.Secret,
		RecoveryProof:   "recovery-proof-expired-invitation-012345678901234567890123",
	})
	if !errors.Is(err, domain.ErrInvitationExpired) {
		t.Fatalf("expired invitation should return the expired error, got %v", err)
	}
}

func TestInvitationIdempotencyUsesCorePrincipalNotForwardedActor(t *testing.T) {
	ctx, database := newMigrationTestDatabase(t)
	if err := InitializeSchema(ctx, database); err != nil {
		t.Fatal("initialize identity schema", err)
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
	if err := InitializeSchema(ctx, database); err != nil {
		t.Fatal("initialize enrollment schema", err)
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
		AttemptID: "attempt-enrollment-1", AgentID: uuid.NewString(),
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
	if _, err := database.Collection(credentialsCollectionName).UpdateOne(ctx, bson.M{"_id": first.OTLPCredential.ID}, bson.M{"$set": bson.M{"expires_at": time.Now().Add(-time.Second)}}); err != nil {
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
	if _, err := database.Collection(credentialsCollectionName).UpdateOne(ctx, bson.M{"_id": first.OTLPCredential.ID}, bson.M{"$set": bson.M{"expires_at": first.OTLPCredential.ExpiresAt}}); err != nil {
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
	if status.Status != "EXCHANGED" || status.AgentID != command.AgentID || status.EnrollmentID != first.EnrollmentID || status.InvitationID != invitation.InvitationID {
		t.Fatalf("Core status does not reflect enrolled identity: %+v", status)
	}
	if status.EnrollmentID == first.Credential || status.EnrollmentID == first.CredentialID {
		t.Fatal("Core enrollment status must expose immutable Enrollment ID, never credential ID or secret")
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
		AttemptID: "attempt-second-agent", AgentID: uuid.NewString(), InvitationToken: secondInvitation.Secret,
		RecoveryProof: "recovery-proof-second-agent-012345678901234567890123456789",
	}); !errors.Is(err, domain.ErrEnrollmentConflict) {
		t.Fatalf("Node already bound to another Agent should conflict, got %v", err)
	}

	transition, err := useCases.Gate.Close(ctx, "node-enrollment-1", "gate-close-enrollment-1")
	if err != nil {
		t.Fatal("close enrollment gate", err)
	}
	if transition.ActiveInstallationID != command.AgentID || transition.ActiveBindingID != first.EnrollmentID {
		t.Fatalf("gate transition lost enrolled binding: %+v", transition)
	}
	replay, err := useCases.Gate.Close(ctx, "node-enrollment-1", "gate-close-enrollment-1")
	if err != nil || replay.Version != transition.Version {
		t.Fatalf("gate close retry should return its original version: replay=%+v err=%v", replay, err)
	}
	if err := useCases.Gate.Complete(ctx, "node-enrollment-1", "gate-close-enrollment-1", transition.Version, domain.EnrollmentGateClosed); err != nil {
		t.Fatalf("complete closed gate: %v", err)
	}
	if _, err := useCases.Create.Execute(ctx, usecase.CreateInvitationCommand{
		OperationID: "operation-after-close", CorePrincipalID: "core-service", IdempotencyKey: "idempotency-after-close",
		ActorID: "core-service", NodeID: "node-enrollment-1",
	}); !errors.Is(err, domain.ErrInvitationRejected) {
		t.Fatalf("closed gate should reject new invitations, got %v", err)
	}
}

func TestTargetedReEnrollmentAndOrdinaryReuseRejection(t *testing.T) {
	ctx, database := newMigrationTestDatabase(t)
	if err := InitializeSchema(ctx, database); err != nil {
		t.Fatal("initialize enrollment schema", err)
	}
	store, err := NewMongoEnrollmentStore(database, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal("create enrollment store", err)
	}
	useCases := newTestEnrollmentUseCases(store, store.credentials, usecase.EnrollmentLifetimes{
		DefaultInviteTTL: 10 * time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: 24 * time.Hour,
	}, "wss://fleet.example.test/v1/opamp")

	agentID := uuid.NewString()
	const primaryNode = "node-target-primary"
	const otherNode = "node-target-other"

	// Creating a targeted invitation for an unknown agent must fail closed.
	if _, err := useCases.Create.Execute(ctx, usecase.CreateInvitationCommand{
		OperationID: "op-target-missing", CorePrincipalID: "core", IdempotencyKey: "key-target-missing",
		ActorID: "operator", NodeID: primaryNode, TargetAgentID: agentID,
	}); !errors.Is(err, domain.ErrEnrollmentNotFound) {
		t.Fatalf("targeted invite for missing agent must fail, got %v", err)
	}

	firstInvite, err := useCases.Create.Execute(ctx, usecase.CreateInvitationCommand{
		OperationID: "op-origin", CorePrincipalID: "core", IdempotencyKey: "key-origin",
		ActorID: "operator", NodeID: primaryNode,
	})
	if err != nil {
		t.Fatal("create initial invite", err)
	}
	first, err := useCases.Exchange.Execute(ctx, usecase.ExchangeInvitationCommand{
		AttemptID: "attempt-origin", AgentID: agentID, InvitationToken: firstInvite.Secret,
		RecoveryProof: "recovery-proof-origin-012345678901234567890123456789",
	})
	if err != nil {
		t.Fatal("exchange initial invite", err)
	}

	// Ordinary invitation must reject an existing active AgentID.
	ordinaryActiveInvite, err := useCases.Create.Execute(ctx, usecase.CreateInvitationCommand{
		OperationID: "op-ord-active", CorePrincipalID: "core", IdempotencyKey: "key-ord-active",
		ActorID: "operator", NodeID: otherNode,
	})
	if err != nil {
		t.Fatal("create ordinary invite while active", err)
	}
	if _, err := useCases.Exchange.Execute(ctx, usecase.ExchangeInvitationCommand{
		AttemptID: "attempt-ord-active", AgentID: agentID, InvitationToken: ordinaryActiveInvite.Secret,
		RecoveryProof: "recovery-proof-ord-active-0123456789012345678901",
	}); !errors.Is(err, domain.ErrEnrollmentConflict) {
		t.Fatalf("ordinary invite must reject active AgentID, got %v", err)
	}

	// Targeted invitation must reject while the Agent still has an ACTIVE enrollment.
	if _, err := useCases.Create.Execute(ctx, usecase.CreateInvitationCommand{
		OperationID: "op-target-while-active", CorePrincipalID: "core", IdempotencyKey: "key-target-while-active",
		ActorID: "operator", NodeID: primaryNode, TargetAgentID: agentID,
	}); !errors.Is(err, domain.ErrEnrollmentConflict) {
		t.Fatalf("targeted invite for active agent must conflict, got %v", err)
	}

	// Revoke first enrollment via exact generation; Agent identity persists as REVOKED.
	if err := useCases.Revoke.Execute(ctx, port.RevokeEnrollmentCommand{
		NodeID: primaryNode, AgentID: agentID, ExpectedBindingID: first.EnrollmentID,
	}); err != nil {
		t.Fatal("revoke active enrollment", err)
	}

	// Ordinary invitation must reject an existing revoked AgentID too (AC07).
	ordinaryRevokedInvite, err := useCases.Create.Execute(ctx, usecase.CreateInvitationCommand{
		OperationID: "op-ord-revoked", CorePrincipalID: "core", IdempotencyKey: "key-ord-revoked",
		ActorID: "operator", NodeID: primaryNode,
	})
	if err != nil {
		t.Fatal("create ordinary invite while revoked", err)
	}
	if _, err := useCases.Exchange.Execute(ctx, usecase.ExchangeInvitationCommand{
		AttemptID: "attempt-ord-revoked", AgentID: agentID, InvitationToken: ordinaryRevokedInvite.Secret,
		RecoveryProof: "recovery-proof-ord-revoked-012345678901234567890",
	}); !errors.Is(err, domain.ErrEnrollmentConflict) {
		t.Fatalf("ordinary invite must reject revoked AgentID, got %v", err)
	}

	// Cross-Node targeted re-enrollment is out of scope and must conflict.
	if _, err := useCases.Create.Execute(ctx, usecase.CreateInvitationCommand{
		OperationID: "op-target-cross-node", CorePrincipalID: "core", IdempotencyKey: "key-target-cross-node",
		ActorID: "operator", NodeID: otherNode, TargetAgentID: agentID,
	}); !errors.Is(err, domain.ErrEnrollmentConflict) {
		t.Fatalf("cross-Node targeted invite must conflict, got %v", err)
	}

	// Targeted invitation on previous Node succeeds; wrong AgentID is rejected.
	targetedInvite, err := useCases.Create.Execute(ctx, usecase.CreateInvitationCommand{
		OperationID: "op-target-valid", CorePrincipalID: "core", IdempotencyKey: "key-target-valid",
		ActorID: "operator", NodeID: primaryNode, TargetAgentID: agentID,
	})
	if err != nil {
		t.Fatal("create targeted invite", err)
	}
	if _, err := useCases.Exchange.Execute(ctx, usecase.ExchangeInvitationCommand{
		AttemptID: "attempt-wrong-agent", AgentID: uuid.NewString(), InvitationToken: targetedInvite.Secret,
		RecoveryProof: "recovery-proof-wrong-agent-012345678901234567890",
	}); !errors.Is(err, domain.ErrInvitationRejected) {
		t.Fatalf("targeted invite must reject wrong AgentID, got %v", err)
	}
	second, err := useCases.Exchange.Execute(ctx, usecase.ExchangeInvitationCommand{
		AttemptID: "attempt-target-valid", AgentID: agentID, InvitationToken: targetedInvite.Secret,
		RecoveryProof: "recovery-proof-target-valid-01234567890123456789",
	})
	if err != nil {
		t.Fatalf("valid targeted re-enrollment failed: %v", err)
	}
	if second.AgentID != agentID || second.EnrollmentID == first.EnrollmentID || second.CredentialID == first.CredentialID {
		t.Fatalf("unexpected targeted re-enrollment result: first=%+v second=%+v", first, second)
	}
	if _, err := useCases.Recover.Execute(ctx, "attempt-target-valid", agentID, "wrong-recovery-proof-0123456789012345678901234567"); !errors.Is(err, domain.ErrEnrollmentRecoveryRejected) {
		t.Fatalf("wrong recovery proof must be rejected, got %v", err)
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
	Revoke   usecase.RevokeEnrollmentCredentialsUseCase
}

func newTestEnrollmentUseCases(store *MongoEnrollmentStore, revoker port.EnrollmentCredentialRevoker, lifetimes usecase.EnrollmentLifetimes, endpoint string) testEnrollmentUseCases {
	return testEnrollmentUseCases{
		Create:   usecase.CreateInvitationUseCase{Store: store, Lifetimes: lifetimes},
		Cancel:   usecase.CancelInvitationUseCase{Store: store, Lifetimes: lifetimes},
		Exchange: usecase.ExchangeInvitationUseCase{Store: store, Lifetimes: lifetimes, OpAMPEndpoint: endpoint},
		Recover:  usecase.RecoverEnrollmentUseCase{Store: store, Lifetimes: lifetimes},
		Gate:     usecase.ManageEnrollmentGateUseCase{Store: store, Lifetimes: lifetimes},
		Queries:  usecase.QueryEnrollmentUseCase{Reader: store, Lifetimes: lifetimes},
		Revoke:   usecase.RevokeEnrollmentCredentialsUseCase{Revoker: revoker},
	}
}
