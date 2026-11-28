//go:build integration

package mongodb

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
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
	invite := func(suffix string) usecase.InvitationResult {
		t.Helper()
		result, err := create.Execute(ctx, usecase.CreateInvitationCommand{OperationID: "operation-" + suffix, CorePrincipalID: "core", IdempotencyKey: "key-" + suffix, ActorID: "operator", NodeID: "node-pair"})
		if err != nil {
			t.Fatal("create invitation", err)
		}
		return result
	}
	firstInvite := invite("first")
	command := usecase.ExchangeInvitationCommand{AttemptID: "attempt-first", AgentID: "agent-pair", InvitationToken: firstInvite.Secret, RecoveryProof: "recovery-proof-first-012345678901234567890123456789"}
	first, err := exchange.Execute(ctx, command)
	if err != nil {
		t.Fatal("exchange", err)
	}
	assertCredentialPair(t, ctx, db, firstInvite.InvitationID, first, "ACTIVE")
	replay, err := exchange.Execute(ctx, command)
	if err != nil || replay.CredentialID != first.CredentialID || replay.OTLPCredential == nil || replay.OTLPCredential.ID != first.OTLPCredential.ID {
		t.Fatal("exchange replay changed credentials", err)
	}
	recovered, err := recoverEnrollment.Execute(ctx, command.AttemptID, command.AgentID, command.RecoveryProof)
	if err != nil || recovered.CredentialID != first.CredentialID || recovered.OTLPCredential == nil || recovered.OTLPCredential.ID != first.OTLPCredential.ID {
		t.Fatal("recovery changed credentials", err)
	}
	assertCredentialPair(t, ctx, db, firstInvite.InvitationID, first, "ACTIVE")
	if err := store.credentials.RevokeAgent(ctx, command.AgentID); err != nil {
		t.Fatal("revoke first generation", err)
	}
	secondInvite := invite("second")
	command.AttemptID = "attempt-second"
	command.InvitationToken = secondInvite.Secret
	second, err := exchange.Execute(ctx, command)
	if err != nil {
		t.Fatal("re-enroll", err)
	}
	if firstInvite.InvitationID == secondInvite.InvitationID || first.CredentialID == second.CredentialID || first.OTLPCredential.ID == second.OTLPCredential.ID {
		t.Fatal("re-enrollment must have a new generation and credentials")
	}
	assertCredentialPair(t, ctx, db, firstInvite.InvitationID, first, "REVOKED")
	assertCredentialPair(t, ctx, db, secondInvite.InvitationID, second, "ACTIVE")
	count, err := db.Collection(collectionName).CountDocuments(ctx, bson.M{"agent_id": command.AgentID})
	if err != nil || count != 4 {
		t.Fatalf("expected four historical credentials, got %d: %v", count, err)
	}
	// A generation cannot acquire a second credential for an existing scope,
	// including after revocation. Use an unrelated Agent to isolate this index.
	err = store.credentials.storeEnrollmentCredential(ctx, "other-agent", "", "duplicate-scope-id", "duplicate-scope-token-012345678901234567890123456789", "opamp.connect", firstInvite.InvitationID, nil)
	if !errors.Is(err, domain.ErrEnrollmentConflict) {
		t.Fatalf("duplicate generation/scope must conflict: %v", err)
	}
}

func TestEnrollmentCredentialPairRollbackAndLegacyCompatibility(t *testing.T) {
	ctx, db := newMigrationTestDatabase(t)
	store := pairingTestStore(t, ctx, db)
	const agentID = "agent-rollback"
	const legacyToken = "legacy-otlp-token-012345678901234567890123456789"
	// This existing OTLP credential causes the second insertion to conflict,
	// after the OpAMP insertion has executed inside the enrollment transaction.
	if err := store.credentials.storeScopedCredentialForNode(ctx, agentID, "", "legacy-otlp-id", legacyToken, "otlp.write"); err != nil {
		t.Fatal("seed legacy OTLP credential", err)
	}
	if _, err := store.credentials.VerifyOTLP(ctx, legacyToken); err != nil {
		t.Fatal("legacy OTLP authentication", err)
	}
	if err := store.credentials.StoreActiveCredential(ctx, "legacy-agent", "legacy-opamp-id", "legacy-opamp-token-012345678901234567890123456789"); err != nil {
		t.Fatal("seed legacy OpAMP credential", err)
	}
	if _, err := store.credentials.Verify(ctx, "legacy-opamp-token-012345678901234567890123456789"); err != nil {
		t.Fatal("legacy OpAMP authentication", err)
	}
	if err := EnsureIndexes(ctx, db); err != nil {
		t.Fatal("reconcile indexes with legacy records", err)
	}
	lifetimes := usecase.EnrollmentLifetimes{DefaultInviteTTL: time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: time.Hour}
	create := usecase.CreateInvitationUseCase{Store: store, Lifetimes: lifetimes}
	exchange := usecase.ExchangeInvitationUseCase{Store: store, Lifetimes: lifetimes, OpAMPEndpoint: "wss://fleet.example.test/v1/opamp"}
	invitation, err := create.Execute(ctx, usecase.CreateInvitationCommand{OperationID: "rollback-operation", CorePrincipalID: "core", IdempotencyKey: "rollback-key", ActorID: "operator", NodeID: "rollback-node"})
	if err != nil {
		t.Fatal("create invitation", err)
	}
	_, err = exchange.Execute(ctx, usecase.ExchangeInvitationCommand{AttemptID: "rollback-attempt", AgentID: agentID, InvitationToken: invitation.Secret, RecoveryProof: "rollback-proof-012345678901234567890123456789"})
	if !errors.Is(err, domain.ErrEnrollmentConflict) {
		t.Fatalf("expected second credential conflict: %v", err)
	}
	for _, check := range []struct {
		collection string
		filter     bson.M
		want       int64
	}{
		{collectionName, bson.M{"enrollment_id": invitation.InvitationID}, 0},
		{collectionName, bson.M{"agent_id": agentID}, 1},
		{collectionName, bson.M{"enrollment_id": bson.M{"$exists": false}}, 2},
		{invitationsCollectionName, bson.M{"invitation_id": invitation.InvitationID, "status": string(domain.InvitationPending)}, 1},
		{invitationEscrowName, bson.M{"_id": invitation.InvitationID}, 1},
		{attemptsCollectionName, bson.M{"attempt_id": "rollback-attempt"}, 0},
		{gatesCollectionName, bson.M{"_id": "rollback-node", "bound_agent_ids": agentID}, 0},
	} {
		count, err := db.Collection(check.collection).CountDocuments(ctx, check.filter)
		if err != nil || count != check.want {
			t.Fatalf("rollback invariant in %s: got %d want %d: %v", check.collection, count, check.want, err)
		}
	}
	if _, err := store.credentials.VerifyOTLP(ctx, legacyToken); err != nil {
		t.Fatal("legacy credential changed after rollback", err)
	}
}

func pairingTestStore(t *testing.T, ctx context.Context, db *mongo.Database) *MongoEnrollmentStore {
	t.Helper()
	if err := Migrate(ctx, db); err != nil {
		t.Fatal("migrate", err)
	}
	if err := EnsureIndexes(ctx, db); err != nil {
		t.Fatal("ensure indexes", err)
	}
	store, err := NewMongoEnrollmentStore(db, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal("create store", err)
	}
	return store
}

func assertCredentialPair(t *testing.T, ctx context.Context, db *mongo.Database, enrollmentID string, result domain.EnrollmentResult, status string) {
	t.Helper()
	if result.OTLPCredential == nil {
		t.Fatal("missing OTLP credential")
	}
	cursor, err := db.Collection(collectionName).Find(ctx, bson.M{"enrollment_id": enrollmentID})
	if err != nil {
		t.Fatal("query credential pair", err)
	}
	defer func() { _ = cursor.Close(ctx) }()
	var records []record
	if err := cursor.All(ctx, &records); err != nil {
		t.Fatal("decode credential pair", err)
	}
	if len(records) != 2 {
		t.Fatalf("expected two credentials per enrollment, got %d", len(records))
	}
	expected := map[string]string{"opamp.connect": result.CredentialID, "otlp.write": result.OTLPCredential.ID}
	for _, item := range records {
		if item.EnrollmentID != enrollmentID || item.AgentID != result.AgentID || item.Status != status || expected[item.Scope] != item.CredentialID {
			t.Fatal("incorrect credential pairing")
		}
		if item.Scope == "opamp.connect" && item.NodeID != result.NodeID || item.Scope == "otlp.write" && item.NodeID != "" {
			t.Fatal("existing node ownership changed")
		}
		delete(expected, item.Scope)
	}
	if len(expected) != 0 {
		t.Fatal("credential scope missing")
	}
}
