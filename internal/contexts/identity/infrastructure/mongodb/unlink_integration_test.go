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
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// TestTechnicalUnlinkLifecycle proves concurrent retries, token invalidation,
// exact binding release, retained Agent identity, and historical replay after
// another Agent enrolls.
func TestTechnicalUnlinkLifecycle(t *testing.T) {
	ctx, db := newMigrationTestDatabase(t)
	store := pairingTestStore(t, ctx, db)
	lifetimes := usecase.EnrollmentLifetimes{DefaultInviteTTL: time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: time.Hour}
	create := usecase.CreateInvitationUseCase{Store: store, Lifetimes: lifetimes}
	exchange := usecase.ExchangeInvitationUseCase{Store: store, Lifetimes: lifetimes, OpAMPEndpoint: "wss://fleet.example.test/v1/opamp"}
	invite := func(suffix, targetAgentID string) usecase.InvitationResult {
		t.Helper()
		got, err := create.Execute(ctx, usecase.CreateInvitationCommand{
			OperationID: "invite-" + suffix, CorePrincipalID: "core", IdempotencyKey: "key-" + suffix,
			ActorID: "operator", NodeID: "node", TargetAgentID: targetAgentID,
		})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	enroll := func(i usecase.InvitationResult, agent, suffix string) (domain.EnrollmentResult, string, error) {
		res, err := exchange.Execute(ctx, usecase.ExchangeInvitationCommand{
			AttemptID: "attempt-" + suffix, AgentID: agent, InvitationToken: i.Secret,
			RecoveryProof: "recovery-proof-012345678901234567890123456789",
		})
		if err != nil {
			return res, "", err
		}
		return res, lookupInvitationEnrollmentID(t, ctx, db, i.InvitationID), nil
	}
	agentA := uuid.NewString()
	agentB := uuid.NewString()
	firstInvite := invite("first", "")
	first, firstEnrollmentID, err := enroll(firstInvite, agentA, "first")
	if err != nil {
		t.Fatal(err)
	}
	stale := invite("stale", "")
	gate, err := store.CloseGate(ctx, "node", "unlink-a")
	if err != nil {
		t.Fatal(err)
	}
	cmd := port.UnlinkInstallationCommand{OperationID: "unlink-a", NodeID: "node", AgentID: agentA, ExpectedBindingID: firstEnrollmentID, GateVersion: gate.Version}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- store.UnlinkInstallation(ctx, cmd) }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	assertCredentialPair(t, ctx, db, firstEnrollmentID, first, string(domain.EnrollmentRevoked))
	if agentCount, err := db.Collection(agentsCollectionName).CountDocuments(ctx, bson.M{"_id": agentA}); err != nil || agentCount != 1 {
		t.Fatalf("unlinked Agent must stay in identity_agents: count=%d err=%v", agentCount, err)
	}
	if _, err := store.credentials.Verify(ctx, first.Credential); !errors.Is(err, domain.ErrCredentialRejected) {
		t.Fatalf("revoked OpAMP: %v", err)
	}
	if _, err := store.credentials.VerifyOTLP(ctx, first.OTLPCredential.Token); !errors.Is(err, domain.ErrCredentialRejected) {
		t.Fatalf("revoked OTLP: %v", err)
	}
	if _, err := store.GetActiveInstallationByNode(ctx, "node"); !errors.Is(err, domain.ErrEnrollmentNotFound) {
		t.Fatalf("active binding: %v", err)
	}
	recoverEnrollment := usecase.RecoverEnrollmentUseCase{Store: store, Lifetimes: lifetimes}
	if _, err := recoverEnrollment.Execute(ctx, "attempt-first", agentA, "recovery-proof-012345678901234567890123456789"); !errors.Is(err, domain.ErrEnrollmentRecoveryRejected) {
		t.Fatalf("revoked recovery: %v", err)
	}
	var current gateRecord
	if err := db.Collection(gatesCollectionName).FindOne(ctx, bson.M{"_id": "node"}).Decode(&current); err != nil || current.PendingOperationID != cmd.OperationID || current.Version != cmd.GateVersion || current.Status != "CLOSED" || len(current.BoundAgentIDs) != 0 {
		t.Fatalf("gate: %+v %v", current, err)
	}
	if err := store.CompleteGate(ctx, "node", cmd.OperationID, cmd.GateVersion, domain.EnrollmentGateOpen); err != nil {
		t.Fatal(err)
	}
	if _, _, err := enroll(stale, agentB, "stale"); err == nil {
		t.Fatal("stale invitation accepted")
	}
	if err := db.Collection(invitationEscrowName).FindOne(ctx, bson.M{"_id": stale.InvitationID}).Err(); !errors.Is(err, mongo.ErrNoDocuments) {
		t.Fatalf("stale escrow: %v", err)
	}
	secondInvite := invite("second", "")
	second, secondEnrollmentID, err := enroll(secondInvite, agentB, "second")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UnlinkInstallation(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	assertCredentialPair(t, ctx, db, secondEnrollmentID, second, string(domain.EnrollmentActive))
	// A newer acquisition must remain owned even when the old unlink is retried.
	newer, err := store.CloseGate(ctx, "node", "unlink-b")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UnlinkInstallation(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	if err := db.Collection(gatesCollectionName).FindOne(ctx, bson.M{"_id": "node"}).Decode(&current); err != nil || current.PendingOperationID != "unlink-b" || current.Version != newer.Version {
		t.Fatalf("new gate: %+v %v", current, err)
	}
	next := port.UnlinkInstallationCommand{OperationID: "unlink-b", NodeID: "node", AgentID: agentB, ExpectedBindingID: secondEnrollmentID, GateVersion: newer.Version}
	if err := store.UnlinkInstallation(ctx, next); err != nil {
		t.Fatal(err)
	}
	if err := store.CompleteGate(ctx, "node", next.OperationID, next.GateVersion, domain.EnrollmentGateOpen); err != nil {
		t.Fatal(err)
	}
	thirdInvite := invite("third", agentB)
	third, thirdEnrollmentID, err := enroll(thirdInvite, agentB, "third")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UnlinkInstallation(ctx, next); err != nil {
		t.Fatal(err)
	}
	assertCredentialPair(t, ctx, db, thirdEnrollmentID, third, string(domain.EnrollmentActive))
	cmd.AgentID = agentB
	if err := store.UnlinkInstallation(ctx, cmd); !errors.Is(err, domain.ErrEnrollmentConflict) {
		t.Fatalf("changed replay: %v", err)
	}
}

// TestTechnicalUnlinkRollback forces the final outcome write to fail after
// revocation and binding release, proving the preceding writes are rolled back.
func TestTechnicalUnlinkRollback(t *testing.T) {
	ctx, db := newMigrationTestDatabase(t)
	store := pairingTestStore(t, ctx, db)
	seeded, cmd := seedUnlinkTarget(t, ctx, db, store)
	// Seed a pending invitation and escrow before the injected failure. Both must
	// survive an aborted transaction, as must credentials and gate ownership.
	if _, err := db.Collection(invitationsCollectionName).InsertOne(ctx, invitationRecord{ID: "pending", InvitationID: "pending", NodeID: "node", Status: string(domain.InvitationPending), CorePrincipalID: "core", IdempotencyHash: "pending", TokenHash: "pending"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Collection(invitationEscrowName).InsertOne(ctx, invitationEscrow{InvitationID: "pending", Ciphertext: "test-only", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Collection(gateOperationsName).InsertOne(ctx, bson.M{"_id": "block-outcome", "unlinked": true}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Collection(gateOperationsName).Indexes().CreateOne(ctx, mongo.IndexModel{Keys: bson.D{{Key: "unlinked", Value: 1}}, Options: options.Index().SetUnique(true).SetPartialFilterExpression(bson.M{"unlinked": true})}); err != nil {
		t.Fatal(err)
	}
	if err := store.UnlinkInstallation(ctx, cmd); !errors.Is(err, domain.ErrEnrollmentUnavailable) {
		t.Fatalf("expected rollback: %v", err)
	}
	assertUnlinkUnchanged(t, ctx, store, seeded, cmd)
	var pending invitationRecord
	if err := db.Collection(invitationsCollectionName).FindOne(ctx, bson.M{"_id": "pending"}).Decode(&pending); err != nil || pending.Status != string(domain.InvitationPending) {
		t.Fatalf("invitation rollback: %v %s", err, pending.Status)
	}
	if err := db.Collection(invitationEscrowName).FindOne(ctx, bson.M{"_id": "pending"}).Err(); err != nil {
		t.Fatalf("escrow rollback: %v", err)
	}
}

// TestTechnicalUnlinkFences rejects modified identities, completed acquisitions,
// inconsistent bindings and missing credentials without mutating valid state.
func TestTechnicalUnlinkFences(t *testing.T) {
	ctx, db := newMigrationTestDatabase(t)
	store := pairingTestStore(t, ctx, db)
	seeded, cmd := seedUnlinkTarget(t, ctx, db, store)
	for _, mutate := range []func(*port.UnlinkInstallationCommand){
		func(c *port.UnlinkInstallationCommand) { c.NodeID = "other" },
		func(c *port.UnlinkInstallationCommand) { c.AgentID = uuid.NewString() },
		func(c *port.UnlinkInstallationCommand) { c.ExpectedBindingID = "other" },
		func(c *port.UnlinkInstallationCommand) { c.GateVersion++ },
	} {
		bad := cmd
		mutate(&bad)
		if err := store.UnlinkInstallation(ctx, bad); !errors.Is(err, domain.ErrEnrollmentConflict) {
			t.Fatalf("invalid fence: %v", err)
		}
	}
	assertUnlinkUnchanged(t, ctx, store, seeded, cmd)
	if _, err := db.Collection(gatesCollectionName).UpdateOne(ctx, bson.M{"_id": "node"}, bson.M{"$push": bson.M{"bound_agent_ids": uuid.NewString()}}); err != nil {
		t.Fatal(err)
	}
	if err := store.UnlinkInstallation(ctx, cmd); !errors.Is(err, domain.ErrEnrollmentConflict) {
		t.Fatalf("ambiguous binding: %v", err)
	}
	if _, err := db.Collection(gatesCollectionName).UpdateOne(ctx, bson.M{"_id": "node"}, bson.M{"$set": bson.M{"bound_agent_ids": []string{seeded.agentID}}}); err != nil {
		t.Fatal(err)
	}
	if err := store.CompleteGate(ctx, "node", cmd.OperationID, cmd.GateVersion, domain.EnrollmentGateOpen); err != nil {
		t.Fatal(err)
	}
	if err := store.UnlinkInstallation(ctx, cmd); !errors.Is(err, domain.ErrEnrollmentConflict) {
		t.Fatalf("completed gate: %v", err)
	}
	count, err := db.Collection(credentialsCollectionName).CountDocuments(ctx, bson.M{"enrollment_id": seeded.enrollmentID, "status": string(domain.CredentialActive)})
	if err != nil || count != 2 {
		t.Fatalf("unexpected revocation: %d %v", count, err)
	}
}

// seedUnlinkTarget creates an exact paired binding and acquires its gate.
func seedUnlinkTarget(t *testing.T, ctx context.Context, db *mongo.Database, store *MongoEnrollmentStore) (seededRevocationTarget, port.UnlinkInstallationCommand) {
	t.Helper()
	seeded := seedRevocationPair(t, ctx, db, store.credentials)
	if _, err := store.database.Collection(gatesCollectionName).InsertOne(ctx, gateRecord{NodeID: "node", Status: "OPEN", BoundAgentIDs: []string{seeded.agentID}}); err != nil {
		t.Fatal(err)
	}
	gate, err := store.CloseGate(ctx, "node", "unlink")
	if err != nil {
		t.Fatal(err)
	}
	return seeded, port.UnlinkInstallationCommand{
		OperationID: "unlink", NodeID: "node", AgentID: seeded.agentID, ExpectedBindingID: seeded.enrollmentID, GateVersion: gate.Version,
	}
}

// assertUnlinkUnchanged verifies the transaction left all critical state intact.
func assertUnlinkUnchanged(t *testing.T, ctx context.Context, store *MongoEnrollmentStore, seeded seededRevocationTarget, cmd port.UnlinkInstallationCommand) {
	t.Helper()
	count, err := store.database.Collection(credentialsCollectionName).CountDocuments(ctx, bson.M{"enrollment_id": seeded.enrollmentID, "status": string(domain.CredentialActive)})
	if err != nil || count != 2 {
		t.Fatalf("credentials: %d %v", count, err)
	}
	var gate gateRecord
	if err := store.database.Collection(gatesCollectionName).FindOne(ctx, bson.M{"_id": cmd.NodeID}).Decode(&gate); err != nil || gate.PendingOperationID != cmd.OperationID || gate.Version != cmd.GateVersion || gate.Status != "CLOSED" || len(gate.BoundAgentIDs) != 1 || gate.BoundAgentIDs[0] != cmd.AgentID {
		t.Fatalf("gate: %+v %v", gate, err)
	}
	var op gateOperationRecord
	if err := store.database.Collection(gateOperationsName).FindOne(ctx, bson.M{"_id": cmd.OperationID}).Decode(&op); err != nil || op.Unlinked {
		t.Fatalf("outcome: %+v %v", op, err)
	}
}

// TestTechnicalUnlinkInconsistentState rejects malformed credential generations
// and missing or stale gate ownership without releasing the technical binding.
func TestTechnicalUnlinkInconsistentState(t *testing.T) {
	for _, scenario := range []string{"missing-pair", "mismatch-pair", "partial-pair", "missing-owner", "missing-operation", "revoked-pair"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, db := newMigrationTestDatabase(t)
			store := pairingTestStore(t, ctx, db)
			seeded, cmd := seedUnlinkTarget(t, ctx, db, store)
			creds := db.Collection(credentialsCollectionName)
			var err error
			switch scenario {
			case "missing-pair":
				_, err = creds.DeleteOne(ctx, bson.M{"_id": seeded.otlpID})
			case "mismatch-pair":
				_, err = creds.UpdateOne(ctx, bson.M{"_id": seeded.otlpID}, bson.M{"$set": bson.M{"enrollment_id": "other"}})
			case "partial-pair":
				_, err = creds.UpdateOne(ctx, bson.M{"_id": seeded.otlpID}, bson.M{"$set": bson.M{"status": string(domain.CredentialRevoked)}})
			case "missing-owner":
				_, err = db.Collection(gatesCollectionName).UpdateOne(ctx, bson.M{"_id": "node"}, bson.M{"$unset": bson.M{"pending_operation_id": ""}})
			case "missing-operation":
				cmd.OperationID = "missing"
			case "revoked-pair":
				err = store.credentials.RevokeEnrollment(ctx, port.RevokeEnrollmentCommand{
					NodeID: "node", AgentID: seeded.agentID, ExpectedBindingID: seeded.enrollmentID,
				})
			}
			if err != nil {
				t.Fatal(err)
			}
			err = store.UnlinkInstallation(ctx, cmd)
			if scenario == "revoked-pair" {
				if err != nil {
					t.Fatal(err)
				}
			} else if scenario == "missing-operation" {
				if !errors.Is(err, domain.ErrEnrollmentNotFound) {
					t.Fatalf("missing operation: %v", err)
				}
			} else if !errors.Is(err, domain.ErrEnrollmentConflict) {
				t.Fatalf("expected conflict: %v", err)
			}
			var gate gateRecord
			if err := db.Collection(gatesCollectionName).FindOne(ctx, bson.M{"_id": "node"}).Decode(&gate); err != nil {
				t.Fatal(err)
			}
			if scenario == "revoked-pair" {
				if len(gate.BoundAgentIDs) != 0 {
					t.Fatal("binding not released")
				}
			} else if len(gate.BoundAgentIDs) != 1 || gate.BoundAgentIDs[0] != seeded.agentID {
				t.Fatal("invalid operation released binding")
			}
			if gate.Status != "CLOSED" {
				t.Fatal("unexpected gate opening")
			}
		})
	}
}

// TestTechnicalUnlinkRacesGateCompletion ensures that completion cannot leave
// partially committed unlink effects. If completion wins, the old unlink fence
// is rejected; if unlink wins, completion may release the already-unlinked gate.
func TestTechnicalUnlinkRacesGateCompletion(t *testing.T) {
	ctx, db := newMigrationTestDatabase(t)
	store := pairingTestStore(t, ctx, db)
	seeded, cmd := seedUnlinkTarget(t, ctx, db, store)
	start := make(chan struct{})
	unlinkDone := make(chan error, 1)
	completeDone := make(chan error, 1)
	go func() { <-start; unlinkDone <- store.UnlinkInstallation(ctx, cmd) }()
	go func() {
		<-start
		completeDone <- store.CompleteGate(ctx, cmd.NodeID, cmd.OperationID, cmd.GateVersion, domain.EnrollmentGateOpen)
	}()
	close(start)
	unlinkErr, completeErr := <-unlinkDone, <-completeDone
	if completeErr != nil {
		t.Fatalf("completion: %v", completeErr)
	}
	if unlinkErr != nil && !errors.Is(unlinkErr, domain.ErrEnrollmentConflict) {
		t.Fatalf("unlink: %v", unlinkErr)
	}
	var gate gateRecord
	if err := db.Collection(gatesCollectionName).FindOne(ctx, bson.M{"_id": cmd.NodeID}).Decode(&gate); err != nil {
		t.Fatal(err)
	}
	if gate.Status != "OPEN" || gate.PendingOperationID != "" || gate.Version != cmd.GateVersion+1 {
		t.Fatalf("unexpected completed gate: %+v", gate)
	}
	var op gateOperationRecord
	if err := db.Collection(gateOperationsName).FindOne(ctx, bson.M{"_id": cmd.OperationID}).Decode(&op); err != nil {
		t.Fatal(err)
	}
	if op.Completion == nil || op.Unlinked != (unlinkErr == nil) {
		t.Fatalf("unexpected operation outcome: %+v", op)
	}
	wantStatus, wantBindings := string(domain.CredentialActive), 1
	if unlinkErr == nil {
		wantStatus, wantBindings = string(domain.CredentialRevoked), 0
	}
	count, err := db.Collection(credentialsCollectionName).CountDocuments(ctx, bson.M{"enrollment_id": seeded.enrollmentID, "status": wantStatus})
	if err != nil || count != 2 || len(gate.BoundAgentIDs) != wantBindings {
		t.Fatalf("partial effects: count=%d gate=%+v err=%v", count, gate, err)
	}
}
