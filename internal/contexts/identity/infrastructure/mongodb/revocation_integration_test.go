//go:build integration

package mongodb

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// TestFencedRevocationLifecycle exercises real enrollment, authentication and
// recovery, including a delayed command after a replacement enrollment, while
// retaining the Agent identity in identity_agents.
func TestFencedRevocationLifecycle(t *testing.T) {
	ctx, db := newMigrationTestDatabase(t)
	store := pairingTestStore(t, ctx, db)
	lifetimes := usecase.EnrollmentLifetimes{DefaultInviteTTL: time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: time.Hour}
	create := usecase.CreateInvitationUseCase{Store: store, Lifetimes: lifetimes}
	exchange := usecase.ExchangeInvitationUseCase{Store: store, Lifetimes: lifetimes, OpAMPEndpoint: "wss://fleet.example.test/v1/opamp"}
	recoverEnrollment := usecase.RecoverEnrollmentUseCase{Store: store, Lifetimes: lifetimes}
	agentID := uuid.NewString()
	enroll := func(suffix, targetAgentID string) (domain.EnrollmentResult, string, usecase.ExchangeInvitationCommand) {
		t.Helper()
		invite, err := create.Execute(ctx, usecase.CreateInvitationCommand{
			OperationID: "op-" + suffix, CorePrincipalID: "core", IdempotencyKey: "key-" + suffix,
			ActorID: "operator", NodeID: "node-fenced", TargetAgentID: targetAgentID,
		})
		if err != nil {
			t.Fatal(err)
		}
		command := usecase.ExchangeInvitationCommand{AttemptID: "attempt-" + suffix, AgentID: agentID, InvitationToken: invite.Secret, RecoveryProof: "proof-012345678901234567890123456789"}
		result, err := exchange.Execute(ctx, command)
		if err != nil {
			t.Fatal(err)
		}
		enrollmentID := lookupInvitationEnrollmentID(t, ctx, db, invite.InvitationID)
		return result, enrollmentID, command
	}
	first, firstEnrollmentID, attempt := enroll("first", "")
	target := port.RevokeEnrollmentCommand{AgentID: first.AgentID, NodeID: first.NodeID, ExpectedBindingID: firstEnrollmentID}
	principal, err := store.credentials.Verify(ctx, first.Credential)
	if err != nil {
		t.Fatal(err)
	}
	uid := make([]byte, 16)
	if err := store.credentials.BindAndAuthorize(ctx, principal, uid); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []port.RevokeEnrollmentCommand{
		{AgentID: uuid.NewString(), NodeID: target.NodeID, ExpectedBindingID: target.ExpectedBindingID},
		{AgentID: target.AgentID, NodeID: "wrong", ExpectedBindingID: target.ExpectedBindingID},
		{AgentID: target.AgentID, NodeID: target.NodeID, ExpectedBindingID: first.OTLPCredential.ID},
	} {
		if err := store.credentials.RevokeEnrollment(ctx, bad); !errors.Is(err, domain.ErrEnrollmentConflict) {
			t.Fatalf("wrong target: %v", err)
		}
	}
	missing := target
	missing.ExpectedBindingID = uuid.NewString()
	if err := store.credentials.RevokeEnrollment(ctx, missing); !errors.Is(err, domain.ErrEnrollmentNotFound) {
		t.Fatalf("missing target: %v", err)
	}
	assertCredentialPair(t, ctx, db, firstEnrollmentID, first, string(domain.EnrollmentActive))
	// Concurrent callers must converge on the same terminal pair.
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- store.credentials.RevokeEnrollment(ctx, target) }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	assertCredentialPair(t, ctx, db, firstEnrollmentID, first, string(domain.EnrollmentRevoked))
	if agentCount, err := db.Collection(agentsCollectionName).CountDocuments(ctx, bson.M{"_id": agentID}); err != nil || agentCount != 1 {
		t.Fatalf("revoked Agent identity must remain in identity_agents: count=%d err=%v", agentCount, err)
	}
	if _, err := store.credentials.Verify(ctx, first.Credential); !errors.Is(err, domain.ErrCredentialRejected) {
		t.Fatalf("OpAMP: %v", err)
	}
	if _, err := store.credentials.VerifyOTLP(ctx, first.OTLPCredential.Token); !errors.Is(err, domain.ErrCredentialRejected) {
		t.Fatalf("OTLP: %v", err)
	}
	if err := store.credentials.BindAndAuthorize(ctx, principal, uid); !errors.Is(err, domain.ErrSessionUnauthorized) {
		t.Fatalf("session: %v", err)
	}
	if _, err := recoverEnrollment.Execute(ctx, attempt.AttemptID, attempt.AgentID, attempt.RecoveryProof); !errors.Is(err, domain.ErrEnrollmentRecoveryRejected) {
		t.Fatalf("recovery: %v", err)
	}
	second, secondEnrollmentID, _ := enroll("second", agentID)
	if err := store.credentials.RevokeEnrollment(ctx, target); err != nil {
		t.Fatal(err)
	}
	assertCredentialPair(t, ctx, db, firstEnrollmentID, first, string(domain.EnrollmentRevoked))
	assertCredentialPair(t, ctx, db, secondEnrollmentID, second, string(domain.EnrollmentActive))
	if _, err := store.credentials.VerifyOTLP(ctx, second.OTLPCredential.Token); err != nil {
		t.Fatal(err)
	}
}

// TestFencedRevocationRejectsInconsistentPairs verifies that no ambiguous
// generation is repaired implicitly, and that expiry does not prevent revoke.
func TestFencedRevocationRejectsInconsistentPairs(t *testing.T) {
	for _, scenario := range []string{"missing", "mismatch", "partial", "expired"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, db := newMigrationTestDatabase(t)
			store := pairingTestStore(t, ctx, db)
			seeded := seedRevocationPair(t, ctx, db, store.credentials)
			collection := db.Collection(credentialsCollectionName)
			var err error
			switch scenario {
			case "missing":
				_, err = collection.DeleteOne(ctx, bson.M{"_id": seeded.otlpID})
			case "mismatch":
				_, err = collection.UpdateOne(ctx, bson.M{"_id": seeded.otlpID}, bson.M{"$set": bson.M{"enrollment_id": "other"}})
			case "partial":
				_, err = collection.UpdateOne(ctx, bson.M{"_id": seeded.otlpID}, bson.M{"$set": bson.M{"status": string(domain.CredentialRevoked)}})
			case "expired":
				_, err = collection.UpdateOne(ctx, bson.M{"_id": seeded.otlpID}, bson.M{"$set": bson.M{"expires_at": time.Now().Add(-time.Hour)}})
			}
			if err != nil {
				t.Fatal(err)
			}
			err = store.credentials.RevokeEnrollment(ctx, port.RevokeEnrollmentCommand{
				AgentID: seeded.agentID, NodeID: "node", ExpectedBindingID: seeded.enrollmentID,
			})
			want := string(domain.CredentialActive)
			if scenario == "expired" {
				if err != nil {
					t.Fatal(err)
				}
				want = string(domain.CredentialRevoked)
			} else if !errors.Is(err, domain.ErrEnrollmentConflict) {
				t.Fatalf("expected conflict: %v", err)
			}
			var anchor credentialRecord
			if err := collection.FindOne(ctx, bson.M{"_id": seeded.opampID}).Decode(&anchor); err != nil || anchor.Status != want {
				t.Fatalf("anchor state: %s, %v", anchor.Status, err)
			}
		})
	}
}

// TestFencedRevocationRollback proves the transaction-scoped primitive can be
// composed with later unlink writes without committing its own transaction.
func TestFencedRevocationRollback(t *testing.T) {
	ctx, db := newMigrationTestDatabase(t)
	store := pairingTestStore(t, ctx, db)
	seeded := seedRevocationPair(t, ctx, db, store.credentials)
	session, err := db.Client().StartSession()
	if err != nil {
		t.Fatal(err)
	}
	defer session.EndSession(ctx)
	injected := errors.New("injected later unlink failure")
	_, err = session.WithTransaction(ctx, func(txCtx context.Context) (any, error) {
		if err := store.credentials.revokeEnrollmentInTransaction(txCtx, port.RevokeEnrollmentCommand{
			AgentID: seeded.agentID, NodeID: "node", ExpectedBindingID: seeded.enrollmentID,
		}); err != nil {
			return nil, err
		}
		return nil, injected
	})
	if !errors.Is(err, injected) {
		t.Fatal(err)
	}
	count, err := db.Collection(credentialsCollectionName).CountDocuments(ctx, bson.M{"enrollment_id": seeded.enrollmentID, "status": string(domain.CredentialActive)})
	if err != nil || count != 2 {
		t.Fatalf("rollback failed: %d %v", count, err)
	}
}

type seededRevocationTarget struct {
	agentID      string
	enrollmentID string
	opampID      string
	otlpID       string
}

// seedRevocationPair creates exact test identities without involving escrow.
func seedRevocationPair(t *testing.T, ctx context.Context, db *mongo.Database, store *MongoCredentialStore) seededRevocationTarget {
	t.Helper()
	target := seededRevocationTarget{
		agentID:      uuid.NewString(),
		enrollmentID: uuid.NewString(),
		opampID:      "opamp-" + uuid.NewString(),
		otlpID:       "otlp-" + uuid.NewString(),
	}
	parsedID, err := domain.ParseAgentID(target.agentID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if _, err := db.Collection(agentsCollectionName).InsertOne(ctx, agentRecord{ID: target.agentID, RegisteredAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Collection(enrollmentsCollectionName).InsertOne(ctx, enrollmentRecord{
		ID: target.enrollmentID, AgentID: target.agentID, InvitationID: uuid.NewString(),
		NodeID: "node", Status: string(domain.EnrollmentActive), EnrolledAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		id    string
		scope domain.CredentialScope
	}{{target.opampID, domain.ScopeOpAMPConnect}, {target.otlpID, domain.ScopeOTLPWrite}} {
		if err := store.insertEnrollmentCredential(ctx, target.enrollmentID, parsedID, item.id, item.id+"-012345678901234567890123456789", item.scope, now, nil); err != nil {
			t.Fatal(err)
		}
	}
	return target
}
