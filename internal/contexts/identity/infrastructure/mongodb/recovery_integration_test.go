//go:build integration

package mongodb

import (
	"errors"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestRecoveryCredentialLifecycle(t *testing.T) {
	ctx, db := newMigrationTestDatabase(t)
	store := pairingTestStore(t, ctx, db)
	lifetimes := usecase.EnrollmentLifetimes{DefaultInviteTTL: time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: time.Hour}
	create := usecase.CreateInvitationUseCase{Store: store, Lifetimes: lifetimes}
	exchange := usecase.ExchangeInvitationUseCase{Store: store, Lifetimes: lifetimes, OpAMPEndpoint: "wss://fleet.example.test/v1/opamp"}
	recoverEnrollment := usecase.RecoverEnrollmentUseCase{Store: store, Lifetimes: lifetimes}
	agentID := uuid.NewString()
	enroll := func(suffix, targetAgentID string) (usecase.ExchangeInvitationCommand, domain.EnrollmentResult) {
		t.Helper()
		invite, err := create.Execute(ctx, usecase.CreateInvitationCommand{
			OperationID: "operation-" + suffix, CorePrincipalID: "core", IdempotencyKey: "key-" + suffix,
			ActorID: "operator", NodeID: "node-recovery", TargetAgentID: targetAgentID,
		})
		if err != nil {
			t.Fatal("create invitation", err)
		}
		command := usecase.ExchangeInvitationCommand{AttemptID: "attempt-" + suffix, AgentID: agentID, InvitationToken: invite.Secret, RecoveryProof: "recovery-proof-012345678901234567890123456789"}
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
	firstCommand, first := enroll("first", "")
	assertRecovery(firstCommand, first, true)
	if err := store.credentials.RevokeEnrollment(ctx, port.RevokeEnrollmentCommand{
		AgentID: first.AgentID, NodeID: first.NodeID, ExpectedBindingID: first.EnrollmentID,
	}); err != nil {
		t.Fatal("revoke", err)
	}
	assertRecovery(firstCommand, first, false)
	secondCommand, second := enroll("second", agentID)
	assertRecovery(firstCommand, first, false)
	assertRecovery(secondCommand, second, true)
	lookup, err := store.GetInstallationByAgentID(ctx, second.AgentID)
	if err != nil || lookup.Status != string(domain.EnrollmentActive) || lookup.NodeID != second.NodeID || lookup.EnrollmentID != second.EnrollmentID {
		t.Fatal("active lookup must win over revoked history", err)
	}
	oldStatus, err := store.GetStatus(ctx, "operation-first")
	if err != nil || oldStatus.EnrollmentID != first.EnrollmentID || oldStatus.EnrollmentID == lookup.EnrollmentID {
		t.Fatal("old invitation must retain its original generation", err)
	}
	newStatus, err := store.GetStatus(ctx, "operation-second")
	if err != nil || newStatus.EnrollmentID != lookup.EnrollmentID {
		t.Fatal("current invitation and installation must identify the same generation", err)
	}
	collection := db.Collection(credentialsCollectionName)
	opampFilter := bson.M{"_id": second.CredentialID}
	otlpFilter := bson.M{"_id": second.OTLPCredential.ID}
	var opamp credentialRecord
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
	update(otlpFilter, bson.M{"$set": bson.M{"enrollment_id": "wrong-generation"}})
	assertRecovery(secondCommand, second, false)
	update(otlpFilter, bson.M{"$set": bson.M{"enrollment_id": opamp.EnrollmentID}})
	update(otlpFilter, bson.M{"$set": bson.M{"expires_at": time.Now().Add(-time.Minute)}})
	assertRecovery(secondCommand, second, false)
	update(otlpFilter, bson.M{"$set": bson.M{"expires_at": second.OTLPCredential.ExpiresAt}})
	assertRecovery(secondCommand, second, true)
	if _, err := collection.UpdateOne(ctx, otlpFilter, bson.M{"$set": bson.M{"status": string(domain.CredentialRevoked)}}); err != nil {
		t.Fatal("revoke only OTLP fixture", err)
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
	agentID := uuid.NewString()
	parsedID, err := domain.ParseAgentID(agentID)
	if err != nil {
		t.Fatal(err)
	}
	enrollmentID := uuid.NewString()
	now := time.Now().UTC()
	if _, err := db.Collection(agentsCollectionName).InsertOne(ctx, agentRecord{ID: agentID, RegisteredAt: now}); err != nil {
		t.Fatal("seed agent", err)
	}
	if err := store.credentials.insertEnrollmentCredential(ctx, enrollmentID, parsedID, "otlp-id", "otlp-only-token-012345678901234567890123456789", domain.ScopeOTLPWrite, now, nil); err != nil {
		t.Fatal("seed OTLP", err)
	}
	got, err := store.GetInstallationByAgentID(ctx, agentID)
	if err != nil || got.Status != "UNKNOWN" || got.EnrollmentID != "" {
		t.Fatalf("OTLP without enrollment must not yield active/revoked enrollment: got=%+v err=%v", got, err)
	}
	if _, err := db.Collection(enrollmentsCollectionName).InsertOne(ctx, enrollmentRecord{
		ID: enrollmentID, AgentID: agentID, InvitationID: uuid.NewString(), NodeID: "node-lookup", Status: string(domain.EnrollmentActive), EnrolledAt: now,
	}); err != nil {
		t.Fatal("seed enrollment", err)
	}
	if err := store.credentials.insertEnrollmentCredential(ctx, enrollmentID, parsedID, "opamp-id", "opamp-only-token-012345678901234567890123456789", domain.ScopeOpAMPConnect, now, nil); err != nil {
		t.Fatal("seed OpAMP", err)
	}
	got, err = store.GetInstallationByAgentID(ctx, agentID)
	if err != nil || got.NodeID != "node-lookup" || got.Status != string(domain.EnrollmentActive) || got.EnrollmentID != enrollmentID {
		t.Fatalf("expected active enrollment installation: got=%+v err=%v", got, err)
	}
	if err := store.credentials.RevokeEnrollment(ctx, port.RevokeEnrollmentCommand{
		AgentID: agentID, NodeID: "node-lookup", ExpectedBindingID: enrollmentID,
	}); err != nil {
		t.Fatal("revoke enrollment", err)
	}
	got, err = store.GetInstallationByAgentID(ctx, agentID)
	if err != nil || got.NodeID != "node-lookup" || got.Status != string(domain.EnrollmentRevoked) || got.EnrollmentID != enrollmentID {
		t.Fatalf("expected revoked enrollment installation: got=%+v err=%v", got, err)
	}
	if _, err := store.GetActiveInstallationByNode(ctx, "node-lookup"); !errors.Is(err, domain.ErrEnrollmentNotFound) {
		t.Fatal("expected no active binding", err)
	}
}
