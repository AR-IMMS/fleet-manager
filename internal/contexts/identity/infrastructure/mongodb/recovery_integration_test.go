//go:build integration

package mongodb

import (
	"errors"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestRecoveryCredentialLifecycle(t *testing.T) {
	ctx, db := newMigrationTestDatabase(t)
	store := pairingTestStore(t, ctx, db)
	lifetimes := usecase.EnrollmentLifetimes{DefaultInviteTTL: time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: time.Hour}
	create := usecase.CreateInvitationUseCase{Store: store, Lifetimes: lifetimes}
	exchange := usecase.ExchangeInvitationUseCase{Store: store, Lifetimes: lifetimes, OpAMPEndpoint: "wss://fleet.example.test/v1/opamp"}
	recoverEnrollment := usecase.RecoverEnrollmentUseCase{Store: store, Lifetimes: lifetimes}
	enroll := func(suffix string) (usecase.ExchangeInvitationCommand, domain.EnrollmentResult) {
		t.Helper()
		invite, err := create.Execute(ctx, usecase.CreateInvitationCommand{OperationID: "operation-" + suffix, CorePrincipalID: "core", IdempotencyKey: "key-" + suffix, ActorID: "operator", NodeID: "node-recovery"})
		if err != nil {
			t.Fatal("create invitation", err)
		}
		command := usecase.ExchangeInvitationCommand{AttemptID: "attempt-" + suffix, AgentID: "agent-recovery", InvitationToken: invite.Secret, RecoveryProof: "recovery-proof-012345678901234567890123456789"}
		result, err := exchange.Execute(ctx, command)
		if err != nil {
			t.Fatal("exchange", err)
		}
		return command, result
	}
	assertRecovery := func(command usecase.ExchangeInvitationCommand, expected domain.EnrollmentResult, allowed bool) {
		t.Helper()
		recovered, recoveryErr := recoverEnrollment.Execute(ctx, command.AttemptID, command.AgentID, command.RecoveryProof)
		replayed, replayErr := exchange.Execute(ctx, command)
		for _, outcome := range []struct {
			result domain.EnrollmentResult
			err    error
		}{{recovered, recoveryErr}, {replayed, replayErr}} {
			if allowed {
				if outcome.err != nil || outcome.result.CredentialID != expected.CredentialID || outcome.result.Credential != expected.Credential || outcome.result.OTLPCredential == nil || outcome.result.OTLPCredential.ID != expected.OTLPCredential.ID || outcome.result.OTLPCredential.Token != expected.OTLPCredential.Token {
					t.Fatal("expected original credential pair", outcome.err)
				}
			} else if !errors.Is(outcome.err, domain.ErrEnrollmentRecoveryRejected) || outcome.result.Credential != "" || outcome.result.OTLPCredential != nil {
				t.Fatal("expected rejection without credentials", outcome.err)
			}
		}
	}
	firstCommand, first := enroll("first")
	assertRecovery(firstCommand, first, true)
	if err := store.credentials.RevokeAgent(ctx, first.AgentID); err != nil {
		t.Fatal("revoke", err)
	}
	assertRecovery(firstCommand, first, false)
	secondCommand, second := enroll("second")
	assertRecovery(firstCommand, first, false)
	assertRecovery(secondCommand, second, true)
	lookup, err := store.GetInstallationByAgentID(ctx, second.AgentID)
	if err != nil || lookup.Status != "ACTIVE" || lookup.NodeID != second.NodeID || lookup.CredentialID != second.CredentialID {
		t.Fatal("active lookup must win over revoked history", err)
	}
	oldStatus, err := store.GetStatus(ctx, "operation-first")
	if err != nil || oldStatus.CredentialID != first.CredentialID || oldStatus.CredentialID == lookup.CredentialID {
		t.Fatal("old invitation must retain its original generation", err)
	}
	newStatus, err := store.GetStatus(ctx, "operation-second")
	if err != nil || newStatus.CredentialID != lookup.CredentialID {
		t.Fatal("current invitation and installation must identify the same generation", err)
	}
	collection := db.Collection(collectionName)
	opampFilter := bson.M{"credential_id": second.CredentialID}
	otlpFilter := bson.M{"credential_id": second.OTLPCredential.ID}
	var opamp record
	if err := collection.FindOne(ctx, opampFilter).Decode(&opamp); err != nil {
		t.Fatal("read credential generation", err)
	}
	update := func(filter, change bson.M) {
		t.Helper()
		result, err := collection.UpdateOne(ctx, filter, change)
		if err != nil || result.MatchedCount != 1 {
			t.Fatal("update fixture", err)
		}
	}
	update(otlpFilter, bson.M{"$unset": bson.M{"enrollment_id": ""}})
	assertRecovery(secondCommand, second, false)
	update(opampFilter, bson.M{"$unset": bson.M{"enrollment_id": ""}})
	// Exact escrow IDs, hashes, scope, Node and invitation prove the legacy pair.
	assertRecovery(secondCommand, second, true)
	update(opampFilter, bson.M{"$set": bson.M{"enrollment_id": opamp.EnrollmentID}})
	update(otlpFilter, bson.M{"$set": bson.M{"enrollment_id": "wrong-generation"}})
	assertRecovery(secondCommand, second, false)
	update(otlpFilter, bson.M{"$set": bson.M{"enrollment_id": opamp.EnrollmentID}})
	update(otlpFilter, bson.M{"$set": bson.M{"expires_at": time.Now().Add(-time.Minute)}})
	assertRecovery(secondCommand, second, false)
	update(otlpFilter, bson.M{"$set": bson.M{"expires_at": second.OTLPCredential.ExpiresAt}})
	assertRecovery(secondCommand, second, true)
	if err := store.credentials.Revoke(ctx, second.OTLPCredential.ID); err != nil {
		t.Fatal("revoke only OTLP", err)
	}
	assertRecovery(secondCommand, second, false)
	if _, err := collection.DeleteOne(ctx, otlpFilter); err != nil {
		t.Fatal("delete OTLP fixture", err)
	}
	assertRecovery(secondCommand, second, false)
}

func TestInstallationLookupIgnoresOTLPRecords(t *testing.T) {
	ctx, db := newMigrationTestDatabase(t)
	store := pairingTestStore(t, ctx, db)
	if err := store.credentials.storeScopedCredentialForNode(ctx, "otlp-only", "", "otlp-id", "otlp-only-token-012345678901234567890123456789", "otlp.write"); err != nil {
		t.Fatal("seed OTLP", err)
	}
	if _, err := store.GetInstallationByAgentID(ctx, "otlp-only"); !errors.Is(err, domain.ErrEnrollmentNotFound) {
		t.Fatal("OTLP must not represent installation", err)
	}
	if err := store.credentials.storeCredentialForNode(ctx, "otlp-only", "node-lookup", "opamp-id", "opamp-only-token-012345678901234567890123456789"); err != nil {
		t.Fatal("seed OpAMP", err)
	}
	got, err := store.GetInstallationByAgentID(ctx, "otlp-only")
	if err != nil || got.NodeID != "node-lookup" || got.Status != "ACTIVE" || got.CredentialID != "opamp-id" {
		t.Fatal("expected OpAMP installation", err)
	}
	if err := store.credentials.Revoke(ctx, "opamp-id"); err != nil {
		t.Fatal("revoke OpAMP", err)
	}
	got, err = store.GetInstallationByAgentID(ctx, "otlp-only")
	if err != nil || got.NodeID != "node-lookup" || got.Status != "REVOKED" || got.CredentialID != "opamp-id" {
		t.Fatal("active OTLP must not shadow revoked OpAMP", err)
	}
	if _, err := store.GetActiveInstallationByNode(ctx, "node-lookup"); !errors.Is(err, domain.ErrEnrollmentNotFound) {
		t.Fatal("expected no active binding", err)
	}
}
