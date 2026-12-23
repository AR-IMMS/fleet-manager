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

func TestRevokeAgentRevokesActiveEnrollmentCredentialsAndPendingInvitations(t *testing.T) {
	ctx, db := newMigrationTestDatabase(t)
	store := pairingTestStore(t, ctx, db)
	lifetimes := usecase.EnrollmentLifetimes{
		DefaultInviteTTL: 10 * time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: time.Hour,
	}
	create := usecase.CreateInvitationUseCase{Store: store, Lifetimes: lifetimes}
	exchange := usecase.ExchangeInvitationUseCase{Store: store, Lifetimes: lifetimes, OpAMPEndpoint: "wss://fleet.example.test/v1/opamp"}

	const nodeID = "node-revoke-full"
	agentID := uuid.NewString()

	invite, err := create.Execute(ctx, usecase.CreateInvitationCommand{
		CorePrincipalID: "core", IdempotencyKey: "key-revoke-full-1", ActorID: "operator", NodeID: nodeID,
	})
	if err != nil {
		t.Fatal("create first invitation", err)
	}
	enrolled, err := exchange.Execute(ctx, usecase.ExchangeInvitationCommand{
		AttemptID: "attempt-revoke-full-1", AgentID: agentID, InvitationToken: invite.Secret,
		RecoveryProof: "recovery-proof-revoke-full-012345678901234567890",
	})
	if err != nil {
		t.Fatal("exchange", err)
	}

	// Extra pending invitation for the same Node must be cancelled during revoke.
	pendingInvite, err := create.Execute(ctx, usecase.CreateInvitationCommand{
		CorePrincipalID: "core", IdempotencyKey: "key-revoke-full-pending", ActorID: "operator", NodeID: nodeID,
	})
	if err != nil {
		t.Fatal("create pending invitation", err)
	}

	// Mismatched agent_id or node_id must conflict without mutating state.
	if err := store.RevokeAgent(ctx, port.RevokeAgentCommand{
		AgentID: uuid.NewString(), EnrollmentID: enrolled.EnrollmentID, NodeID: nodeID,
	}); !errors.Is(err, domain.ErrEnrollmentConflict) {
		t.Fatalf("mismatched agent_id got %v, want ErrEnrollmentConflict", err)
	}
	if err := store.RevokeAgent(ctx, port.RevokeAgentCommand{
		AgentID: agentID, EnrollmentID: enrolled.EnrollmentID, NodeID: "other-node",
	}); !errors.Is(err, domain.ErrEnrollmentConflict) {
		t.Fatalf("mismatched node_id got %v, want ErrEnrollmentConflict", err)
	}
	if err := store.RevokeAgent(ctx, port.RevokeAgentCommand{
		AgentID: agentID, EnrollmentID: uuid.NewString(), NodeID: nodeID,
	}); !errors.Is(err, domain.ErrEnrollmentNotFound) {
		t.Fatalf("missing enrollment_id got %v, want ErrEnrollmentNotFound", err)
	}

	cmd := port.RevokeAgentCommand{
		AgentID: agentID, EnrollmentID: enrolled.EnrollmentID, NodeID: nodeID, Reason: "MANUAL_UNLINK",
	}
	if err := store.RevokeAgent(ctx, cmd); err != nil {
		t.Fatalf("RevokeAgent: %v", err)
	}
	// Idempotent replay succeeds.
	if err := store.RevokeAgent(ctx, cmd); err != nil {
		t.Fatalf("RevokeAgent replay: %v", err)
	}

	assertCredentialPair(t, ctx, db, enrolled.EnrollmentID, enrolled, string(domain.EnrollmentRevoked))
	if _, err := store.credentials.Verify(ctx, enrolled.Credential); !errors.Is(err, domain.ErrCredentialRejected) {
		t.Fatalf("revoked OpAMP token verify=%v", err)
	}
	if _, err := store.credentials.VerifyOTLP(ctx, enrolled.OTLPCredential.Token); !errors.Is(err, domain.ErrCredentialRejected) {
		t.Fatalf("revoked OTLP token verify=%v", err)
	}

	var cancelledPending invitationRecord
	if err := db.Collection(invitationsCollectionName).FindOne(ctx, bson.M{"_id": pendingInvite.InvitationID}).Decode(&cancelledPending); err != nil {
		t.Fatal("read pending invitation", err)
	}
	if cancelledPending.Status != string(domain.InvitationCancelled) {
		t.Fatalf("pending invitation status=%q, want CANCELLED", cancelledPending.Status)
	}
	if escrowCount, err := db.Collection(invitationEscrowName).CountDocuments(ctx, bson.M{"_id": pendingInvite.InvitationID}); err != nil || escrowCount != 0 {
		t.Fatalf("expected escrow deleted for cancelled invitation, count=%d err=%v", escrowCount, err)
	}

	// Redeemed invitation history remains untouched.
	var redeemed invitationRecord
	if err := db.Collection(invitationsCollectionName).FindOne(ctx, bson.M{"_id": invite.InvitationID}).Decode(&redeemed); err != nil {
		t.Fatal("read redeemed invitation", err)
	}
	if redeemed.Status != string(domain.InvitationRedeemed) {
		t.Fatalf("redeemed invitation status=%q, want REDEEMED", redeemed.Status)
	}
}

func TestRevokeAgentPendingOnlyNodeWithEmptyAgentAndEnrollmentID(t *testing.T) {
	ctx, db := newMigrationTestDatabase(t)
	store := pairingTestStore(t, ctx, db)
	lifetimes := usecase.EnrollmentLifetimes{
		DefaultInviteTTL: 10 * time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: time.Hour,
	}
	create := usecase.CreateInvitationUseCase{Store: store, Lifetimes: lifetimes}
	const nodeID = "node-pending-only-revoke"

	// No invitations yet -> still succeeds idempotently.
	if err := store.RevokeAgent(ctx, port.RevokeAgentCommand{NodeID: nodeID, Reason: "ASSET_RETIRED"}); err != nil {
		t.Fatalf("RevokeAgent on node with zero invitations failed: %v", err)
	}

	inv1, err := create.Execute(ctx, usecase.CreateInvitationCommand{
		CorePrincipalID: "core", IdempotencyKey: "key-pending-only-1", ActorID: "operator", NodeID: nodeID,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Seed a second legacy pending invitation directly so RevokeAgent multi-cancel remains covered
	// now that CreateInvitation enforces one active PENDING invitation per node.
	inv2ID := "inv-pending-only-legacy-2"
	if _, err := db.Collection(invitationsCollectionName).InsertOne(ctx, invitationRecord{
		ID:              inv2ID,
		CorePrincipalID: "core",
		IdempotencyHash: "hash-pending-only-2",
		Fingerprint:     "fp-pending-only-2",
		ActorID:         "operator",
		NodeID:          nodeID,
		InvitationID:    inv2ID,
		TokenHash:       "tok-hash-pending-only-2",
		Status:          string(domain.InvitationPending),
		ExpiresAt:       inv1.ExpiresAt,
		CreatedAt:       time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Collection(invitationEscrowName).InsertOne(ctx, invitationEscrow{
		InvitationID: inv2ID,
		Ciphertext:   "legacy-escrow-ciphertext",
		ExpiresAt:    inv1.ExpiresAt,
	}); err != nil {
		t.Fatal(err)
	}

	if err := store.RevokeAgent(ctx, port.RevokeAgentCommand{NodeID: nodeID, Reason: "ASSET_PURGED"}); err != nil {
		t.Fatalf("RevokeAgent pending-only failed: %v", err)
	}

	for _, id := range []string{inv1.InvitationID, inv2ID} {
		var rec invitationRecord
		if err := db.Collection(invitationsCollectionName).FindOne(ctx, bson.M{"_id": id}).Decode(&rec); err != nil {
			t.Fatal(err)
		}
		if rec.Status != string(domain.InvitationCancelled) {
			t.Fatalf("invitation %s status=%q, want CANCELLED", id, rec.Status)
		}
		if escrowCount, err := db.Collection(invitationEscrowName).CountDocuments(ctx, bson.M{"_id": id}); err != nil || escrowCount != 0 {
			t.Fatalf("escrow for %s not deleted: count=%d err=%v", id, escrowCount, err)
		}
	}
}
