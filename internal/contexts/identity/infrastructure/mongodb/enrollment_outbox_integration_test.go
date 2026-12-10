//go:build integration

package mongodb

import (
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestEnrollmentOutboxAtomicityAndLease(t *testing.T) {
	ctx, db := newMigrationTestDatabase(t)
	store := pairingTestStore(t, ctx, db)
	lifetimes := usecase.EnrollmentLifetimes{DefaultInviteTTL: time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: time.Hour}
	create := usecase.CreateInvitationUseCase{Store: store, Lifetimes: lifetimes}
	exchange := usecase.ExchangeInvitationUseCase{Store: store, Lifetimes: lifetimes, OpAMPEndpoint: "wss://fleet.example.test/v1/opamp"}
	inv, err := create.Execute(ctx, usecase.CreateInvitationCommand{OperationID: "outbox-op", CorePrincipalID: "core", IdempotencyKey: "outbox-key", ActorID: "operator", NodeID: "outbox-node"})
	if err != nil {
		t.Fatal(err)
	}
	id := "enrollment:" + inv.InvitationID
	if _, err = db.Collection(enrollmentOutboxName).InsertOne(ctx, bson.M{"_id": id}); err != nil {
		t.Fatal(err)
	}
	agentID := uuid.NewString()
	command := usecase.ExchangeInvitationCommand{AttemptID: "outbox-attempt", AgentID: agentID, InvitationToken: inv.Secret, RecoveryProof: "outbox-recovery-proof-012345678901234567890123456789"}
	if _, err = exchange.Execute(ctx, command); err == nil {
		t.Fatal("expected event insertion failure")
	}
	for _, check := range []struct {
		collection string
		filter     bson.M
		want       int64
	}{
		{agentsCollectionName, bson.M{"_id": agentID}, 0},
		{enrollmentsCollectionName, bson.M{"agent_id": agentID}, 0},
		{credentialsCollectionName, bson.M{"agent_id": agentID}, 0},
		{invitationsCollectionName, bson.M{"invitation_id": inv.InvitationID, "status": string(domain.InvitationPending)}, 1},
		{attemptsCollectionName, bson.M{"attempt_id": command.AttemptID}, 0},
	} {
		count, err := db.Collection(check.collection).CountDocuments(ctx, check.filter)
		if err != nil || count != check.want {
			t.Fatalf("rollback %s: %d %v", check.collection, count, err)
		}
	}
	if _, err = db.Collection(enrollmentOutboxName).DeleteOne(ctx, bson.M{"_id": id}); err != nil {
		t.Fatal(err)
	}
	result, err := exchange.Execute(ctx, command)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = exchange.Execute(ctx, command); err != nil {
		t.Fatal(err)
	}
	count, err := db.Collection(enrollmentOutboxName).CountDocuments(ctx, bson.M{"_id": id})
	if err != nil || count != 1 {
		t.Fatalf("duplicate event: %d %v", count, err)
	}
	queue := NewMongoEnrollmentOutbox(db)
	now := time.Now().UTC().Add(time.Second)
	event, err := queue.Claim(ctx, now, time.Minute, "worker-1")
	if err != nil || event == nil || event.SchemaVersion != 2 || event.Data.FleetBindingID != result.EnrollmentID {
		t.Fatalf("claim failed: event=%+v err=%v", event, err)
	}
	event, err = queue.Claim(ctx, now, time.Minute, "worker-2")
	if err != nil || event != nil {
		t.Fatal("leased event claimed twice")
	}
	event, err = queue.Claim(ctx, now.Add(2*time.Minute), time.Minute, "worker-2")
	if err != nil || event == nil {
		t.Fatal("expired lease not recovered")
	}
	if err = queue.MarkDelivered(ctx, id, "worker-1", "inv_stale", now); err == nil {
		t.Fatal("stale owner acknowledged")
	}
	if err = queue.MarkDelivered(ctx, id, "worker-2", "inv_current", now); err != nil {
		t.Fatal(err)
	}
	event, err = queue.Claim(ctx, now.Add(4*time.Minute), time.Minute, "worker-3")
	if err != nil || event != nil {
		t.Fatal("delivered event claimed again")
	}
	page, err := store.ListInstallations(ctx, port.InstallationListQuery{Limit: 1, NodeID: "outbox-node", Status: "ACTIVE"})
	if err != nil || len(page.Items) != 1 || page.Items[0].EnrollmentID != result.EnrollmentID {
		t.Fatal("canonical list mismatch", err)
	}
}
