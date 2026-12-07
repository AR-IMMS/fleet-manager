//go:build integration

package mongodb

import (
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestVerifierBindingAndRevocationFence(t *testing.T) {
	ctx, db := newMigrationTestDatabase(t)
	if err := InitializeSchema(ctx, db); err != nil {
		t.Fatal("initialize schema", err)
	}
	store, err := NewMongoEnrollmentStore(db, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal("create enrollment store", err)
	}
	lifetimes := usecase.EnrollmentLifetimes{DefaultInviteTTL: time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: time.Hour}
	create := usecase.CreateInvitationUseCase{Store: store, Lifetimes: lifetimes}
	exchange := usecase.ExchangeInvitationUseCase{Store: store, Lifetimes: lifetimes, OpAMPEndpoint: "wss://fleet.example.test/v1/opamp"}
	verifier := store.credentials

	seed := func(suffix string) (domain.EnrollmentResult, domain.Principal) {
		t.Helper()
		invite, inviteErr := create.Execute(ctx, usecase.CreateInvitationCommand{
			OperationID:     "op-seed-" + suffix,
			CorePrincipalID: "core",
			IdempotencyKey:  "key-seed-" + suffix,
			ActorID:         "operator",
			NodeID:          "node-seed-" + suffix,
		})
		if inviteErr != nil {
			t.Fatal("create seed invitation", inviteErr)
		}
		result, exchangeErr := exchange.Execute(ctx, usecase.ExchangeInvitationCommand{
			AttemptID:       "attempt-seed-" + suffix,
			AgentID:         uuid.NewString(),
			InvitationToken: invite.Secret,
			RecoveryProof:   "recovery-proof-" + suffix + "-012345678901234567890123456789",
		})
		if exchangeErr != nil {
			t.Fatal("exchange seed invitation", exchangeErr)
		}
		principal, verifyErr := verifier.Verify(ctx, result.Credential)
		if verifyErr != nil {
			t.Fatal("verify seeded credential", verifyErr)
		}
		return result, principal
	}

	firstResult, first := seed("a")
	uid := []byte("0123456789abcdef")
	if err := verifier.BindAndAuthorize(ctx, first, uid); err != nil {
		t.Fatalf("first binding rejected: %v", err)
	}
	if err := verifier.BindAndAuthorize(ctx, first, uid); err != nil {
		t.Fatalf("same UID reconnect rejected: %v", err)
	}
	if err := verifier.BindAndAuthorize(ctx, first, []byte("fedcba9876543210")); !errors.Is(err, domain.ErrUIDConflict) {
		t.Fatalf("different UID rebind should conflict, got %v", err)
	}

	_, second := seed("b")
	if err := verifier.BindAndAuthorize(ctx, second, uid); !errors.Is(err, domain.ErrUIDConflict) {
		t.Fatalf("UID shared by distinct installations should conflict, got %v", err)
	}

	thirdResult, third := seed("c")
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _ = verifier.BindAndAuthorize(ctx, third, []byte("aaaaaaaaaaaaaaaa")) }()
	go func() {
		defer wg.Done()
		_ = verifier.RevokeEnrollment(ctx, port.RevokeEnrollmentCommand{
			AgentID: third.AgentID().String(), NodeID: "node-seed-c", ExpectedBindingID: third.EnrollmentID(),
		})
	}()
	wg.Wait()
	if err := verifier.BindAndAuthorize(ctx, third, []byte("aaaaaaaaaaaaaaaa")); !errors.Is(err, domain.ErrSessionUnauthorized) {
		t.Fatalf("post-revocation session check should be denied, got %v", err)
	}
	if _, err := verifier.Verify(ctx, thirdResult.Credential); !errors.Is(err, domain.ErrCredentialRejected) {
		t.Fatalf("revoked credential should not authenticate, got %v", err)
	}
	var stored bson.M
	if err := db.Collection(credentialsCollectionName).FindOne(ctx, bson.M{"_id": firstResult.CredentialID}).Decode(&stored); err != nil {
		t.Fatal("load persisted credential", err)
	}
	if stored["credential_hash"] == firstResult.Credential {
		t.Fatal("raw credential was persisted")
	}

	// Negative scope, expiration, revoked generation, and missing Agent checks (AC11/AC12).
	if _, err := verifier.Verify(ctx, firstResult.OTLPCredential.Token); !errors.Is(err, domain.ErrCredentialRejected) {
		t.Fatalf("OTLP token must be rejected by OpAMP Verify, got %v", err)
	}
	if _, err := verifier.VerifyOTLP(ctx, firstResult.Credential); !errors.Is(err, domain.ErrCredentialRejected) {
		t.Fatalf("OpAMP token must be rejected by VerifyOTLP, got %v", err)
	}
	if _, err := verifier.VerifyOTLP(ctx, thirdResult.OTLPCredential.Token); !errors.Is(err, domain.ErrCredentialRejected) {
		t.Fatalf("revoked enrollment OTLP token must be rejected, got %v", err)
	}
	if otlpIdentity, err := verifier.VerifyOTLP(ctx, firstResult.OTLPCredential.Token); err != nil || otlpIdentity.AgentID != first.AgentID().String() {
		t.Fatalf("active OTLP token verification failed: identity=%+v err=%v", otlpIdentity, err)
	}
	expiredAt := time.Now().UTC().Add(-time.Minute)
	if _, err := db.Collection(credentialsCollectionName).UpdateOne(ctx, bson.M{"_id": firstResult.OTLPCredential.ID}, bson.M{"$set": bson.M{"expires_at": expiredAt}}); err != nil {
		t.Fatal("expire OTLP credential", err)
	}
	if _, err := verifier.VerifyOTLP(ctx, firstResult.OTLPCredential.Token); !errors.Is(err, domain.ErrCredentialRejected) {
		t.Fatalf("expired OTLP token must be rejected, got %v", err)
	}
	if _, err := db.Collection(agentsCollectionName).DeleteOne(ctx, bson.M{"_id": first.AgentID().String()}); err != nil {
		t.Fatal("delete agent record for fail-closed check", err)
	}
	if _, err := verifier.Verify(ctx, firstResult.Credential); !errors.Is(err, domain.ErrCredentialRejected) {
		t.Fatalf("missing Agent record must fail closed on Verify, got %v", err)
	}
}

func requireIntegrationDependency(t *testing.T, message string) {
	t.Helper()
	if os.Getenv("FLEET_REQUIRE_INTEGRATION") == "true" {
		t.Fatal(message)
	}
	t.Skip(message)
}
