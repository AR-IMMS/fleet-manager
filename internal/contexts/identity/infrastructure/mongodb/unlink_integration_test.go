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
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// TestTechnicalUnlinkLifecycle proves concurrent retries, token invalidation,
// exact binding release, and historical replay after another Agent enrolls.
func TestTechnicalUnlinkLifecycle(t *testing.T) {
	ctx, db := newMigrationTestDatabase(t)
	store := pairingTestStore(t, ctx, db)
	lifetimes := usecase.EnrollmentLifetimes{DefaultInviteTTL: time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: time.Hour}
	create := usecase.CreateInvitationUseCase{Store: store, Lifetimes: lifetimes}
	exchange := usecase.ExchangeInvitationUseCase{Store: store, Lifetimes: lifetimes, OpAMPEndpoint: "wss://fleet.example.test/v1/opamp"}
	invite := func(suffix string) usecase.InvitationResult {
		t.Helper()
		got, err := create.Execute(ctx, usecase.CreateInvitationCommand{OperationID: "invite-" + suffix, CorePrincipalID: "core", IdempotencyKey: "key-" + suffix, ActorID: "operator", NodeID: "node"})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	enroll := func(i usecase.InvitationResult, agent, suffix string) (domain.EnrollmentResult, error) {
		return exchange.Execute(ctx, usecase.ExchangeInvitationCommand{AttemptID: "attempt-" + suffix, AgentID: agent, InvitationToken: i.Secret, RecoveryProof: "recovery-proof-012345678901234567890123456789"})
	}
	firstInvite := invite("first")
	first, err := enroll(firstInvite, "agent-a", "first")
	if err != nil {
		t.Fatal(err)
	}
	stale := invite("stale")
	gate, err := store.CloseGate(ctx, "node", "unlink-a")
	if err != nil {
		t.Fatal(err)
	}
	cmd := port.UnlinkInstallationCommand{OperationID: "unlink-a", NodeID: "node", AgentID: "agent-a", ExpectedBindingID: first.CredentialID, GateVersion: gate.Version}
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
	assertCredentialPair(t, ctx, db, firstInvite.InvitationID, first, "REVOKED")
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
	if _, err := recoverEnrollment.Execute(ctx, "attempt-first", "agent-a", "recovery-proof-012345678901234567890123456789"); !errors.Is(err, domain.ErrEnrollmentRecoveryRejected) {
		t.Fatalf("revoked recovery: %v", err)
	}
	var current gateRecord
	if err := db.Collection(gatesCollectionName).FindOne(ctx, bson.M{"_id": "node"}).Decode(&current); err != nil || current.PendingOperationID != cmd.OperationID || current.Version != cmd.GateVersion || current.Status != "CLOSED" || len(current.BoundAgentIDs) != 0 {
		t.Fatalf("gate: %+v %v", current, err)
	}
	if err := store.CompleteGate(ctx, "node", cmd.OperationID, cmd.GateVersion, domain.EnrollmentGateOpen); err != nil {
		t.Fatal(err)
	}
	if _, err := enroll(stale, "agent-b", "stale"); err == nil {
		t.Fatal("stale invitation accepted")
	}
	if err := db.Collection(invitationEscrowName).FindOne(ctx, bson.M{"_id": stale.InvitationID}).Err(); !errors.Is(err, mongo.ErrNoDocuments) {
		t.Fatalf("stale escrow: %v", err)
	}
	secondInvite := invite("second")
	second, err := enroll(secondInvite, "agent-b", "second")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UnlinkInstallation(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	assertCredentialPair(t, ctx, db, secondInvite.InvitationID, second, "ACTIVE")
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
	next := port.UnlinkInstallationCommand{OperationID: "unlink-b", NodeID: "node", AgentID: "agent-b", ExpectedBindingID: second.CredentialID, GateVersion: newer.Version}
	if err := store.UnlinkInstallation(ctx, next); err != nil {
		t.Fatal(err)
	}
	if err := store.CompleteGate(ctx, "node", next.OperationID, next.GateVersion, domain.EnrollmentGateOpen); err != nil {
		t.Fatal(err)
	}
	thirdInvite := invite("third")
	third, err := enroll(thirdInvite, "agent-b", "third")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UnlinkInstallation(ctx, next); err != nil {
		t.Fatal(err)
	}
	assertCredentialPair(t, ctx, db, thirdInvite.InvitationID, third, "ACTIVE")
	cmd.AgentID = "agent-b"
	if err := store.UnlinkInstallation(ctx, cmd); !errors.Is(err, domain.ErrEnrollmentConflict) {
		t.Fatalf("changed replay: %v", err)
	}
}

// TestTechnicalUnlinkRollback forces the final outcome write to fail after
// revocation and binding release, proving the preceding writes are rolled back.
func TestTechnicalUnlinkRollback(t *testing.T) {
	ctx, db := newMigrationTestDatabase(t)
	store := pairingTestStore(t, ctx, db)
	cmd := seedUnlinkTarget(t, ctx, store)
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
	assertUnlinkUnchanged(t, ctx, store, cmd)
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
	cmd := seedUnlinkTarget(t, ctx, store)
	for _, mutate := range []func(*port.UnlinkInstallationCommand){
		func(c *port.UnlinkInstallationCommand) { c.NodeID = "other" }, func(c *port.UnlinkInstallationCommand) { c.AgentID = "other" }, func(c *port.UnlinkInstallationCommand) { c.ExpectedBindingID = "other" }, func(c *port.UnlinkInstallationCommand) { c.GateVersion++ },
	} {
		bad := cmd
		mutate(&bad)
		if err := store.UnlinkInstallation(ctx, bad); !errors.Is(err, domain.ErrEnrollmentConflict) {
			t.Fatalf("invalid fence: %v", err)
		}
	}
	assertUnlinkUnchanged(t, ctx, store, cmd)
	if _, err := db.Collection(gatesCollectionName).UpdateOne(ctx, bson.M{"_id": "node"}, bson.M{"$push": bson.M{"bound_agent_ids": "other"}}); err != nil {
		t.Fatal(err)
	}
	if err := store.UnlinkInstallation(ctx, cmd); !errors.Is(err, domain.ErrEnrollmentConflict) {
		t.Fatalf("ambiguous binding: %v", err)
	}
	if _, err := db.Collection(gatesCollectionName).UpdateOne(ctx, bson.M{"_id": "node"}, bson.M{"$pull": bson.M{"bound_agent_ids": "other"}}); err != nil {
		t.Fatal(err)
	}
	if err := store.CompleteGate(ctx, "node", cmd.OperationID, cmd.GateVersion, domain.EnrollmentGateOpen); err != nil {
		t.Fatal(err)
	}
	if err := store.UnlinkInstallation(ctx, cmd); !errors.Is(err, domain.ErrEnrollmentConflict) {
		t.Fatalf("completed gate: %v", err)
	}
	count, err := db.Collection(collectionName).CountDocuments(ctx, bson.M{"enrollment_id": "generation", "status": "ACTIVE"})
	if err != nil || count != 2 {
		t.Fatalf("unexpected revocation: %d %v", count, err)
	}
}

// seedUnlinkTarget creates an exact paired binding and acquires its gate.
func seedUnlinkTarget(t *testing.T, ctx context.Context, store *MongoEnrollmentStore) port.UnlinkInstallationCommand {
	t.Helper()
	seedRevocationPair(t, ctx, store.credentials)
	if _, err := store.database.Collection(gatesCollectionName).InsertOne(ctx, gateRecord{NodeID: "node", Status: "OPEN", BoundAgentIDs: []string{"agent"}}); err != nil {
		t.Fatal(err)
	}
	gate, err := store.CloseGate(ctx, "node", "unlink")
	if err != nil {
		t.Fatal(err)
	}
	return port.UnlinkInstallationCommand{OperationID: "unlink", NodeID: "node", AgentID: "agent", ExpectedBindingID: "opamp", GateVersion: gate.Version}
}

// assertUnlinkUnchanged verifies the transaction left all critical state intact.
func assertUnlinkUnchanged(t *testing.T, ctx context.Context, store *MongoEnrollmentStore, cmd port.UnlinkInstallationCommand) {
	t.Helper()
	count, err := store.database.Collection(collectionName).CountDocuments(ctx, bson.M{"enrollment_id": "generation", "status": "ACTIVE"})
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
	for _, scenario := range []string{"missing-pair", "legacy-pair", "partial-pair", "missing-owner", "missing-operation", "revoked-pair"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, db := newMigrationTestDatabase(t)
			store := pairingTestStore(t, ctx, db)
			cmd := seedUnlinkTarget(t, ctx, store)
			creds := db.Collection(collectionName)
			var err error
			switch scenario {
			case "missing-pair":
				_, err = creds.DeleteOne(ctx, bson.M{"credential_id": "otlp"})
			case "legacy-pair":
				_, err = creds.UpdateMany(ctx, bson.M{}, bson.M{"$unset": bson.M{"enrollment_id": ""}})
			case "partial-pair":
				_, err = creds.UpdateOne(ctx, bson.M{"credential_id": "otlp"}, bson.M{"$set": bson.M{"status": "REVOKED"}})
			case "missing-owner":
				_, err = db.Collection(gatesCollectionName).UpdateOne(ctx, bson.M{"_id": "node"}, bson.M{"$unset": bson.M{"pending_operation_id": ""}})
			case "missing-operation":
				cmd.OperationID = "missing"
			case "revoked-pair":
				err = store.credentials.RevokeEnrollment(ctx, port.RevokeEnrollmentCommand{NodeID: "node", AgentID: "agent", ExpectedBindingID: "opamp"})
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
			} else if len(gate.BoundAgentIDs) != 1 || gate.BoundAgentIDs[0] != "agent" {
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
	cmd := seedUnlinkTarget(t, ctx, store)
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
	wantStatus, wantBindings := "ACTIVE", 1
	if unlinkErr == nil {
		wantStatus, wantBindings = "REVOKED", 0
	}
	count, err := db.Collection(collectionName).CountDocuments(ctx, bson.M{"enrollment_id": "generation", "status": wantStatus})
	if err != nil || count != 2 || len(gate.BoundAgentIDs) != wantBindings {
		t.Fatalf("partial effects: count=%d gate=%+v err=%v", count, gate, err)
	}
}
