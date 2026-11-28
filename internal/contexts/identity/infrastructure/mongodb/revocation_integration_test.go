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
	"go.mongodb.org/mongo-driver/v2/bson"
)

// TestFencedRevocationLifecycle exercises real enrollment, authentication and
// recovery, including a delayed command after a replacement enrollment.
func TestFencedRevocationLifecycle(t *testing.T) {
	ctx, db := newMigrationTestDatabase(t)
	store := pairingTestStore(t, ctx, db)
	lifetimes := usecase.EnrollmentLifetimes{DefaultInviteTTL: time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: time.Hour}
	create := usecase.CreateInvitationUseCase{Store: store, Lifetimes: lifetimes}
	exchange := usecase.ExchangeInvitationUseCase{Store: store, Lifetimes: lifetimes, OpAMPEndpoint: "wss://fleet.example.test/v1/opamp"}
	recoverEnrollment := usecase.RecoverEnrollmentUseCase{Store: store, Lifetimes: lifetimes}
	enroll := func(suffix string) (domain.EnrollmentResult, string, usecase.ExchangeInvitationCommand) {
		t.Helper()
		invite, err := create.Execute(ctx, usecase.CreateInvitationCommand{OperationID: "op-" + suffix, CorePrincipalID: "core", IdempotencyKey: "key-" + suffix, ActorID: "operator", NodeID: "node-fenced"})
		if err != nil {
			t.Fatal(err)
		}
		command := usecase.ExchangeInvitationCommand{AttemptID: "attempt-" + suffix, AgentID: "agent-fenced", InvitationToken: invite.Secret, RecoveryProof: "proof-012345678901234567890123456789"}
		result, err := exchange.Execute(ctx, command)
		if err != nil {
			t.Fatal(err)
		}
		return result, invite.InvitationID, command
	}
	first, firstID, attempt := enroll("first")
	target := port.RevokeEnrollmentCommand{AgentID: first.AgentID, NodeID: first.NodeID, ExpectedBindingID: first.CredentialID}
	principal, err := store.credentials.Verify(ctx, first.Credential)
	if err != nil {
		t.Fatal(err)
	}
	uid := make([]byte, 16)
	if err := store.credentials.BindAndAuthorize(ctx, principal, uid); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []port.RevokeEnrollmentCommand{
		{AgentID: "wrong", NodeID: target.NodeID, ExpectedBindingID: target.ExpectedBindingID},
		{AgentID: target.AgentID, NodeID: "wrong", ExpectedBindingID: target.ExpectedBindingID},
		{AgentID: target.AgentID, NodeID: target.NodeID, ExpectedBindingID: first.OTLPCredential.ID},
	} {
		if err := store.credentials.RevokeEnrollment(ctx, bad); !errors.Is(err, domain.ErrEnrollmentConflict) {
			t.Fatalf("wrong target: %v", err)
		}
	}
	missing := target
	missing.ExpectedBindingID = "missing"
	if err := store.credentials.RevokeEnrollment(ctx, missing); !errors.Is(err, domain.ErrEnrollmentNotFound) {
		t.Fatalf("missing target: %v", err)
	}
	assertCredentialPair(t, ctx, db, firstID, first, "ACTIVE")
	// Concurrent callers must converge on the same terminal pair.
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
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
	assertCredentialPair(t, ctx, db, firstID, first, "REVOKED")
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
	second, secondID, _ := enroll("second")
	if err := store.credentials.RevokeEnrollment(ctx, target); err != nil {
		t.Fatal(err)
	}
	assertCredentialPair(t, ctx, db, firstID, first, "REVOKED")
	assertCredentialPair(t, ctx, db, secondID, second, "ACTIVE")
	if _, err := store.credentials.VerifyOTLP(ctx, second.OTLPCredential.Token); err != nil {
		t.Fatal(err)
	}
}

// TestFencedRevocationRejectsInconsistentPairs verifies that no ambiguous
// generation is repaired implicitly, and that expiry does not prevent revoke.
func TestFencedRevocationRejectsInconsistentPairs(t *testing.T) {
	for _, scenario := range []string{"missing", "mismatch", "legacy", "partial", "expired"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, db := newMigrationTestDatabase(t)
			store := pairingTestStore(t, ctx, db)
			seedRevocationPair(t, ctx, store.credentials)
			collection := db.Collection(collectionName)
			var err error
			switch scenario {
			case "missing":
				_, err = collection.DeleteOne(ctx, bson.M{"credential_id": "otlp"})
			case "mismatch":
				_, err = collection.UpdateOne(ctx, bson.M{"credential_id": "otlp"}, bson.M{"$set": bson.M{"enrollment_id": "other"}})
			case "legacy":
				_, err = collection.UpdateMany(ctx, bson.M{}, bson.M{"$unset": bson.M{"enrollment_id": ""}})
			case "partial":
				_, err = collection.UpdateOne(ctx, bson.M{"credential_id": "otlp"}, bson.M{"$set": bson.M{"status": "REVOKED"}})
			case "expired":
				_, err = collection.UpdateOne(ctx, bson.M{"credential_id": "otlp"}, bson.M{"$set": bson.M{"expires_at": time.Now().Add(-time.Hour)}})
			}
			if err != nil {
				t.Fatal(err)
			}
			err = store.credentials.RevokeEnrollment(ctx, port.RevokeEnrollmentCommand{AgentID: "agent", NodeID: "node", ExpectedBindingID: "opamp"})
			want := "ACTIVE"
			if scenario == "expired" {
				if err != nil {
					t.Fatal(err)
				}
				want = "REVOKED"
			} else if !errors.Is(err, domain.ErrEnrollmentConflict) {
				t.Fatalf("expected conflict: %v", err)
			}
			var anchor record
			if err := collection.FindOne(ctx, bson.M{"credential_id": "opamp"}).Decode(&anchor); err != nil || anchor.Status != want {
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
	seedRevocationPair(t, ctx, store.credentials)
	session, err := db.Client().StartSession()
	if err != nil {
		t.Fatal(err)
	}
	defer session.EndSession(ctx)
	injected := errors.New("injected later unlink failure")
	_, err = session.WithTransaction(ctx, func(txCtx context.Context) (any, error) {
		if err := store.credentials.revokeEnrollmentInTransaction(txCtx, port.RevokeEnrollmentCommand{AgentID: "agent", NodeID: "node", ExpectedBindingID: "opamp"}); err != nil {
			return nil, err
		}
		return nil, injected
	})
	if !errors.Is(err, injected) {
		t.Fatal(err)
	}
	count, err := db.Collection(collectionName).CountDocuments(ctx, bson.M{"enrollment_id": "generation", "status": "ACTIVE"})
	if err != nil || count != 2 {
		t.Fatalf("rollback failed: %d %v", count, err)
	}
}

// seedRevocationPair creates exact test identities without involving escrow.
func seedRevocationPair(t *testing.T, ctx context.Context, store *MongoCredentialStore) {
	t.Helper()
	for _, item := range []struct{ id, node, scope string }{{"opamp", "node", "opamp.connect"}, {"otlp", "", "otlp.write"}} {
		if err := store.storeEnrollmentCredential(ctx, "agent", item.node, item.id, item.id+"-012345678901234567890123456789012345", item.scope, "generation", nil); err != nil {
			t.Fatal(err)
		}
	}
}
