//go:build integration

package mongodb

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

func TestEnrollmentCredentialPairing(t *testing.T) {
	ctx, db := newMigrationTestDatabase(t)
	store := pairingTestStore(t, ctx, db)
	lifetimes := usecase.EnrollmentLifetimes{DefaultInviteTTL: time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: time.Hour}
	create := usecase.CreateInvitationUseCase{Store: store, Lifetimes: lifetimes}
	exchange := usecase.ExchangeInvitationUseCase{Store: store, Lifetimes: lifetimes, OpAMPEndpoint: "wss://fleet.example.test/v1/opamp"}
	recoverEnrollment := usecase.RecoverEnrollmentUseCase{Store: store, Lifetimes: lifetimes}
	invite := func(suffix, targetAgentID string) usecase.InvitationResult {
		t.Helper()
		result, err := create.Execute(ctx, usecase.CreateInvitationCommand{
			OperationID: "operation-" + suffix, CorePrincipalID: "core",
			IdempotencyKey: "key-" + suffix, ActorID: "operator", NodeID: "node-pair",
			TargetAgentID: targetAgentID,
		})
		if err != nil {
			t.Fatal("create invitation", err)
		}
		return result
	}
	agentID := uuid.NewString()
	firstInvite := invite("first", "")
	command := usecase.ExchangeInvitationCommand{
		AttemptID: "attempt-first", AgentID: agentID,
		InvitationToken: firstInvite.Secret,
		RecoveryProof:   "recovery-proof-first-012345678901234567890123456789",
	}
	first, err := exchange.Execute(ctx, command)
	if err != nil {
		t.Fatal("exchange", err)
	}
	firstEnrollmentID := lookupInvitationEnrollmentID(t, ctx, db, firstInvite.InvitationID)
	if firstEnrollmentID == "" || firstEnrollmentID == firstInvite.InvitationID {
		t.Fatalf("expected independent enrollment_id, got %q (invitation=%q)", firstEnrollmentID, firstInvite.InvitationID)
	}
	assertCredentialPair(t, ctx, db, firstEnrollmentID, first, string(domain.EnrollmentActive))
	replay, err := exchange.Execute(ctx, command)
	if err != nil || replay.CredentialID != first.CredentialID || replay.OTLPCredential == nil || replay.OTLPCredential.ID != first.OTLPCredential.ID {
		t.Fatal("exchange replay changed credentials", err)
	}
	recovered, err := recoverEnrollment.Execute(ctx, command.AttemptID, command.AgentID, command.RecoveryProof)
	if err != nil || recovered.CredentialID != first.CredentialID || recovered.OTLPCredential == nil || recovered.OTLPCredential.ID != first.OTLPCredential.ID {
		t.Fatal("recovery changed credentials", err)
	}
	assertCredentialPair(t, ctx, db, firstEnrollmentID, first, string(domain.EnrollmentActive))

	if err := store.credentials.RevokeEnrollment(ctx, port.RevokeEnrollmentCommand{
		AgentID: agentID, NodeID: "node-pair", ExpectedBindingID: first.CredentialID,
	}); err != nil {
		t.Fatal("revoke first generation", err)
	}
	secondInvite := invite("second", agentID)
	command.AttemptID = "attempt-second"
	command.InvitationToken = secondInvite.Secret
	second, err := exchange.Execute(ctx, command)
	if err != nil {
		t.Fatal("re-enroll", err)
	}
	secondEnrollmentID := lookupInvitationEnrollmentID(t, ctx, db, secondInvite.InvitationID)
	if secondEnrollmentID == "" || secondEnrollmentID == firstEnrollmentID || secondEnrollmentID == secondInvite.InvitationID {
		t.Fatalf("expected new independent enrollment_id, got %q", secondEnrollmentID)
	}
	if firstInvite.InvitationID == secondInvite.InvitationID || first.CredentialID == second.CredentialID || first.OTLPCredential.ID == second.OTLPCredential.ID {
		t.Fatal("re-enrollment must have a new generation and credentials")
	}
	assertCredentialPair(t, ctx, db, firstEnrollmentID, first, string(domain.EnrollmentRevoked))
	assertCredentialPair(t, ctx, db, secondEnrollmentID, second, string(domain.EnrollmentActive))
	count, err := db.Collection(credentialsCollectionName).CountDocuments(ctx, bson.M{"agent_id": agentID})
	if err != nil || count != 4 {
		t.Fatalf("expected four historical credentials, got %d: %v", count, err)
	}
	agentCount, err := db.Collection(agentsCollectionName).CountDocuments(ctx, bson.M{"_id": agentID})
	if err != nil || agentCount != 1 {
		t.Fatalf("expected one persistent agent record, got %d: %v", agentCount, err)
	}
	// An active generation cannot acquire a second credential for an existing scope.
	parsedAgentID, err := domain.ParseAgentID(agentID)
	if err != nil {
		t.Fatal(err)
	}
	err = store.credentials.insertEnrollmentCredential(ctx, secondEnrollmentID, parsedAgentID, "duplicate-scope-id", "duplicate-scope-token-012345678901234567890123456789", domain.ScopeOpAMPConnect, time.Now().UTC(), nil)
	if !errors.Is(err, domain.ErrEnrollmentConflict) {
		t.Fatalf("duplicate active generation/scope must conflict: %v", err)
	}
}

func TestEnrollmentCredentialPairRollback(t *testing.T) {
	ctx, db := newMigrationTestDatabase(t)
	store := pairingTestStore(t, ctx, db)
	lifetimes := usecase.EnrollmentLifetimes{DefaultInviteTTL: time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: time.Hour}
	create := usecase.CreateInvitationUseCase{Store: store, Lifetimes: lifetimes}
	exchange := usecase.ExchangeInvitationUseCase{Store: store, Lifetimes: lifetimes, OpAMPEndpoint: "wss://fleet.example.test/v1/opamp"}

	// Seed one valid enrollment to obtain an existing OTLP credential ID that
	// collides on the second credential insertion inside the rollback transaction.
	existingInvite, err := create.Execute(ctx, usecase.CreateInvitationCommand{
		OperationID: "seed-operation", CorePrincipalID: "core",
		IdempotencyKey: "seed-key", ActorID: "operator", NodeID: "seed-node",
	})
	if err != nil {
		t.Fatal("create seed invitation", err)
	}
	existingResult, err := exchange.Execute(ctx, usecase.ExchangeInvitationCommand{
		AttemptID: "seed-attempt", AgentID: uuid.NewString(),
		InvitationToken: existingInvite.Secret,
		RecoveryProof:   "seed-proof-0123456789012345678901234567890123456789",
	})
	if err != nil {
		t.Fatal("seed exchange", err)
	}

	rollbackAgentID := uuid.NewString()
	rollbackEnrollmentID := uuid.NewString()
	invitation, err := create.Execute(ctx, usecase.CreateInvitationCommand{
		OperationID: "rollback-operation", CorePrincipalID: "core",
		IdempotencyKey: "rollback-key", ActorID: "operator", NodeID: "rollback-node",
	})
	if err != nil {
		t.Fatal("create invitation", err)
	}
	now := time.Now().UTC()
	_, err = store.Enroll(ctx, domain.EnrollmentAttempt{
		AttemptID:           "rollback-attempt",
		AgentID:             rollbackAgentID,
		EnrollmentID:        rollbackEnrollmentID,
		InvitationTokenHash: tokenDigest(invitation.Secret),
		RecoveryProofHash:   tokenDigest("rollback-proof-012345678901234567890123456789"),
		RecoveryUntil:       now.Add(time.Hour),
		Result: domain.EnrollmentResult{
			AgentID:       rollbackAgentID,
			CredentialID:  "rollback-opamp-id",
			Credential:    "rollback-opamp-token-012345678901234567890123456789",
			OpAMPEndpoint: "wss://fleet.example.test/v1/opamp",
			OTLPCredential: &domain.OTLPCredential{
				ID:    existingResult.OTLPCredential.ID,
				Token: "rollback-otlp-token-012345678901234567890123456789",
				Scope: string(domain.ScopeOTLPWrite),
			},
		},
	})
	if !errors.Is(err, domain.ErrEnrollmentConflict) {
		t.Fatalf("expected second credential conflict: %v", err)
	}
	for _, check := range []struct {
		collection string
		filter     bson.M
		want       int64
	}{
		{agentsCollectionName, bson.M{"_id": rollbackAgentID}, 0},
		{enrollmentsCollectionName, bson.M{"_id": rollbackEnrollmentID}, 0},
		{credentialsCollectionName, bson.M{"enrollment_id": rollbackEnrollmentID}, 0},
		{credentialsCollectionName, bson.M{"agent_id": rollbackAgentID}, 0},
		{invitationsCollectionName, bson.M{"invitation_id": invitation.InvitationID, "status": string(domain.InvitationPending)}, 1},
		{invitationEscrowName, bson.M{"_id": invitation.InvitationID}, 1},
		{attemptsCollectionName, bson.M{"attempt_id": "rollback-attempt"}, 0},
		{gatesCollectionName, bson.M{"_id": "rollback-node", "bound_agent_ids": rollbackAgentID}, 0},
	} {
		count, err := db.Collection(check.collection).CountDocuments(ctx, check.filter)
		if err != nil || count != check.want {
			t.Fatalf("rollback invariant in %s: got %d want %d: %v", check.collection, count, check.want, err)
		}
	}
	if _, err := store.credentials.VerifyOTLP(ctx, existingResult.OTLPCredential.Token); err != nil {
		t.Fatal("existing OTLP credential changed after rollback", err)
	}
}

func pairingTestStore(t *testing.T, ctx context.Context, db *mongo.Database) *MongoEnrollmentStore {
	t.Helper()
	if err := InitializeSchema(ctx, db); err != nil {
		t.Fatal("initialize schema", err)
	}
	store, err := NewMongoEnrollmentStore(db, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal("create store", err)
	}
	return store
}

func lookupInvitationEnrollmentID(t *testing.T, ctx context.Context, db *mongo.Database, invitationID string) string {
	t.Helper()
	var invite invitationRecord
	if err := db.Collection(invitationsCollectionName).FindOne(ctx, bson.M{"invitation_id": invitationID}).Decode(&invite); err != nil {
		t.Fatalf("lookup invitation %q: %v", invitationID, err)
	}
	return invite.EnrollmentID
}

func assertCredentialPair(t *testing.T, ctx context.Context, db *mongo.Database, enrollmentID string, result domain.EnrollmentResult, status string) {
	t.Helper()
	if result.OTLPCredential == nil {
		t.Fatal("missing OTLP credential")
	}
	var agent agentRecord
	if err := db.Collection(agentsCollectionName).FindOne(ctx, bson.M{"_id": result.AgentID}).Decode(&agent); err != nil {
		t.Fatalf("lookup agent %q: %v", result.AgentID, err)
	}
	var enrolled enrollmentRecord
	if err := db.Collection(enrollmentsCollectionName).FindOne(ctx, bson.M{"_id": enrollmentID}).Decode(&enrolled); err != nil {
		t.Fatalf("lookup enrollment %q: %v", enrollmentID, err)
	}
	if enrolled.AgentID != result.AgentID || enrolled.NodeID != result.NodeID || enrolled.Status != status {
		t.Fatalf("unexpected enrollment record: got=%+v result=%+v wantStatus=%s", enrolled, result, status)
	}
	cursor, err := db.Collection(credentialsCollectionName).Find(ctx, bson.M{"enrollment_id": enrollmentID})
	if err != nil {
		t.Fatal("query credential pair", err)
	}
	defer func() { _ = cursor.Close(ctx) }()
	var records []credentialRecord
	if err := cursor.All(ctx, &records); err != nil {
		t.Fatal("decode credential pair", err)
	}
	if len(records) != 2 {
		t.Fatalf("expected two credentials per enrollment, got %d", len(records))
	}
	expected := map[string]string{
		string(domain.ScopeOpAMPConnect): result.CredentialID,
		string(domain.ScopeOTLPWrite):    result.OTLPCredential.ID,
	}
	for _, item := range records {
		if item.EnrollmentID != enrollmentID || item.AgentID != result.AgentID || item.Status != status || expected[item.Scope] != item.ID {
			t.Fatal("incorrect credential pairing")
		}
		delete(expected, item.Scope)
	}
	if len(expected) != 0 {
		t.Fatal("credential scope missing")
	}
}
