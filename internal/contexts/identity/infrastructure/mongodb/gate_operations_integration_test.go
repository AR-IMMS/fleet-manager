//go:build integration

package mongodb

import (
	"errors"
	"sync"
	"testing"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"time"
)

// TestGateCanonicalReplay proves that a historical response is immutable even
// after revocation, completion, store recreation and subsequent acquisition.
func TestGateCanonicalReplay(t *testing.T) {
	ctx, db := newMigrationTestDatabase(t)
	store := pairingTestStore(t, ctx, db)
	const node = "node-replay"
	lifetimes := usecase.EnrollmentLifetimes{DefaultInviteTTL: time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: time.Hour}
	create := usecase.CreateInvitationUseCase{Store: store, Lifetimes: lifetimes}
	exchange := usecase.ExchangeInvitationUseCase{Store: store, Lifetimes: lifetimes, OpAMPEndpoint: "wss://fleet.example.test/v1/opamp"}
	inv, err := create.Execute(ctx, usecase.CreateInvitationCommand{
		OperationID: "op-seed-replay", CorePrincipalID: "core", IdempotencyKey: "key-seed-replay",
		ActorID: "operator", NodeID: node,
	})
	if err != nil {
		t.Fatal(err)
	}
	agentID := uuid.NewString()
	enrolled, err := exchange.Execute(ctx, usecase.ExchangeInvitationCommand{
		AttemptID: "attempt-seed-replay", AgentID: agentID, InvitationToken: inv.Secret,
		RecoveryProof: "proof-seed-replay-012345678901234567890123456789",
	})
	if err != nil {
		t.Fatal(err)
	}
	a, err := store.CloseGate(ctx, node, "op-a")
	if err != nil || a.ActiveBindingID != enrolled.EnrollmentID || a.PreviousState != domain.EnrollmentGateOpen || a.Version != 1 {
		t.Fatalf("acquire: %+v %v", a, err)
	}
	if err := store.credentials.RevokeEnrollment(ctx, port.RevokeEnrollmentCommand{
		AgentID: agentID, NodeID: node, ExpectedBindingID: enrolled.EnrollmentID,
	}); err != nil {
		t.Fatal(err)
	}
	// Recreate the adapter to ensure replay relies on persisted state only.
	store, err = NewMongoEnrollmentStore(db, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	assertReplay := func() {
		t.Helper()
		got, err := store.CloseGate(ctx, node, "op-a")
		if err != nil || got != a {
			t.Fatalf("noncanonical replay: %+v %v", got, err)
		}
	}
	assertReplay()
	if err := store.CompleteGate(ctx, node, "op-a", a.Version+1, domain.EnrollmentGateOpen); !errors.Is(err, domain.ErrEnrollmentConflict) {
		t.Fatalf("wrong version: %v", err)
	}
	if err := store.CompleteGate(ctx, node, "op-a", a.Version, domain.EnrollmentGateOpen); err != nil {
		t.Fatal(err)
	}
	assertReplay()
	b, err := store.CloseGate(ctx, node, "op-b")
	if err != nil || b.Version != 3 || b.ActiveBindingID != "" {
		t.Fatalf("new acquisition: %+v %v", b, err)
	}
	assertReplay()
	if err := store.CompleteGate(ctx, node, "op-a", a.Version, domain.EnrollmentGateOpen); err != nil {
		t.Fatal(err)
	}
	if err := store.CompleteGate(ctx, node, "op-a", a.Version, domain.EnrollmentGateClosed); !errors.Is(err, domain.ErrEnrollmentConflict) {
		t.Fatalf("changed completion: %v", err)
	}
	if _, err := store.CloseGate(ctx, "another-node", "op-a"); !errors.Is(err, domain.ErrEnrollmentConflict) {
		t.Fatalf("cross-node reuse: %v", err)
	}
	var current gateRecord
	if err := db.Collection(gatesCollectionName).FindOne(ctx, bson.M{"_id": node}).Decode(&current); err != nil {
		t.Fatal(err)
	}
	if current.PendingOperationID != "op-b" || current.Version != b.Version || current.Status != "CLOSED" {
		t.Fatalf("stale replay mutated current gate: %+v", current)
	}
	if err := store.CompleteGate(ctx, node, "op-b", b.Version, domain.EnrollmentGateClosed); err != nil {
		t.Fatal(err)
	}
	c, err := store.CloseGate(ctx, node, "op-c")
	if err != nil || c.PreviousState != domain.EnrollmentGateClosed {
		t.Fatalf("closed-state acquisition: %+v %v", c, err)
	}
	if err := store.CompleteGate(ctx, node, "op-c", c.Version, c.PreviousState); err != nil {
		t.Fatal(err)
	}
}

// TestGateConcurrentAcquisitionAndCompletion verifies exclusive ownership and
// that competing completion requests cannot both commit distinct outcomes.
func TestGateConcurrentAcquisitionAndCompletion(t *testing.T) {
	ctx, db := newMigrationTestDatabase(t)
	store := pairingTestStore(t, ctx, db)
	ids := [2]string{"op-one", "op-two"}
	var results [2]port.EnrollmentGateTransition
	var errs [2]error
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range ids {
		wg.Add(1)
		go func(i int) { defer wg.Done(); <-start; results[i], errs[i] = store.CloseGate(ctx, "node-race", ids[i]) }(i)
	}
	close(start)
	wg.Wait()
	winner := 0
	if errs[0] != nil {
		winner = 1
	}
	if errs[winner] != nil || !errors.Is(errs[1-winner], domain.ErrEnrollmentConflict) {
		t.Fatalf("expected one owner: %v", errs)
	}
	if _, err := store.CloseGate(ctx, "other-node", "independent-op"); err != nil {
		t.Fatal(err)
	}
	states := [2]domain.EnrollmentGateStatus{domain.EnrollmentGateOpen, domain.EnrollmentGateClosed}
	start = make(chan struct{})
	for i := range states {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			errs[i] = store.CompleteGate(ctx, "node-race", ids[winner], results[winner].Version, states[i])
		}(i)
	}
	close(start)
	wg.Wait()
	completed := 0
	if errs[0] != nil {
		completed = 1
	}
	if errs[completed] != nil || !errors.Is(errs[1-completed], domain.ErrEnrollmentConflict) {
		t.Fatalf("expected one completion: %v", errs)
	}
	if err := store.CompleteGate(ctx, "node-race", ids[winner], results[winner].Version, states[completed]); err != nil {
		t.Fatal(err)
	}
}

// TestGateTransactionRollback injects duplicate-key failures after the gate
// write, proving the operation record and gate mutation cannot commit separately.
func TestGateTransactionRollback(t *testing.T) {
	ctx, db := newMigrationTestDatabase(t)
	store := pairingTestStore(t, ctx, db)
	operations := db.Collection(gateOperationsName)
	// A test-only unique index rejects a second operation for this Node.
	if _, err := operations.InsertOne(ctx, gateOperationRecord{OperationID: "block-acquire", NodeID: "rollback-node", Kind: gateOperationTransition}); err != nil {
		t.Fatal(err)
	}
	if _, err := operations.Indexes().CreateOne(ctx, mongo.IndexModel{Keys: bson.D{{Key: "node_id", Value: 1}}, Options: options.Index().SetName("test_unique_node").SetUnique(true)}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CloseGate(ctx, "rollback-node", "acquire-fail"); !errors.Is(err, domain.ErrEnrollmentUnavailable) {
		t.Fatalf("acquisition failure: %v", err)
	}
	if err := db.Collection(gatesCollectionName).FindOne(ctx, bson.M{"_id": "rollback-node"}).Err(); !errors.Is(err, mongo.ErrNoDocuments) {
		t.Fatalf("gate initialization escaped rollback: %v", err)
	}
	if err := operations.FindOne(ctx, bson.M{"_id": "acquire-fail"}).Err(); !errors.Is(err, mongo.ErrNoDocuments) {
		t.Fatalf("operation escaped rollback: %v", err)
	}
	a, err := store.CloseGate(ctx, "completion-node", "complete-fail")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := operations.InsertOne(ctx, gateOperationRecord{OperationID: "block-completion", NodeID: "other-completion-node", Kind: gateOperationTransition, Completion: &gateCompletionResult{TargetState: "OPEN", ResultingVersion: 2}}); err != nil {
		t.Fatal(err)
	}
	// Reject the completion write after the gate ownership has been released
	// in the transaction. The transaction must restore the original ownership.
	if _, err := operations.Indexes().CreateOne(ctx, mongo.IndexModel{Keys: bson.D{{Key: "completion.target_state", Value: 1}}, Options: options.Index().SetName("test_unique_completion").SetUnique(true).SetPartialFilterExpression(bson.M{"completion.target_state": bson.M{"$type": "string"}})}); err != nil {
		t.Fatal(err)
	}
	if err := store.CompleteGate(ctx, "completion-node", "complete-fail", a.Version, domain.EnrollmentGateOpen); !errors.Is(err, domain.ErrEnrollmentUnavailable) {
		t.Fatalf("completion failure: %v", err)
	}
	var current gateRecord
	if err := db.Collection(gatesCollectionName).FindOne(ctx, bson.M{"_id": "completion-node"}).Decode(&current); err != nil {
		t.Fatal(err)
	}
	if current.PendingOperationID != "complete-fail" || current.Version != a.Version || current.Status != "CLOSED" {
		t.Fatalf("completion escaped rollback: %+v", current)
	}
	var operation gateOperationRecord
	if err := operations.FindOne(ctx, bson.M{"_id": "complete-fail"}).Decode(&operation); err != nil {
		t.Fatal(err)
	}
	if operation.Completion != nil {
		t.Fatal("completion outcome escaped rollback")
	}
	if err := store.CompleteGate(ctx, "completion-node", "complete-fail", a.Version, domain.EnrollmentGateClosed); err != nil {
		t.Fatal(err)
	}
}
