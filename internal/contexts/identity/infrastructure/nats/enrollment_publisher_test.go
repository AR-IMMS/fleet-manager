package nats

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	platformnats "github.com/AR-IMMS/fleet-manager/internal/platform/nats"
	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"
)

func TestEnrollmentPublisher_LiveNATS(t *testing.T) {
	url := os.Getenv("FLEET_NATS_URL")
	if url == "" {
		t.Skip("set FLEET_NATS_URL to run live NATS EnrollmentPublisher test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	client, err := platformnats.Connect(ctx, platformnats.Options{URL: url, Name: "enroll-pub-test"})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer func() { _ = client.Close(context.Background()) }()

	pub := NewEnrollmentPublisher(client.JetStream())
	bindingID := uuid.NewString()
	ev := domain.EnrollmentCompleted{
		EventID:       "enrollment:" + uuid.NewString(),
		EventType:     platformnats.SubjectEnrollmentCompleted,
		SchemaVersion: 2,
		OccurredAt:    time.Now().UTC(),
		Data: domain.EnrollmentCompletedData{
			OperationID:    "op-1",
			InvitationID:   "inv-1",
			InstallationID: uuid.NewString(),
			NodeID:         "node-1",
			FleetBindingID: bindingID,
		},
	}

	cons, err := client.JetStream().CreateOrUpdateConsumer(ctx, platformnats.StreamEvents, jetstream.ConsumerConfig{
		FilterSubject: platformnats.SubjectEnrollmentCompleted,
		DeliverPolicy: jetstream.DeliverNewPolicy,
	})
	if err != nil {
		t.Fatalf("CreateOrUpdateConsumer: %v", err)
	}

	if err := pub.Publish(ctx, ev); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	// Duplicate with same FleetBindingID should be deduplicated by Nats-Msg-Id.
	if err := pub.Publish(ctx, ev); err != nil {
		t.Fatalf("duplicate Publish: %v", err)
	}

	batch, err := cons.Fetch(2, jetstream.FetchMaxWait(2*time.Second))
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	var got []domain.EnrollmentCompleted
	for msg := range batch.Messages() {
		var decoded domain.EnrollmentCompleted
		if err := json.Unmarshal(msg.Data(), &decoded); err != nil {
			t.Fatalf("Unmarshal: %v", err)
		}
		got = append(got, decoded)
		_ = msg.Ack()
	}
	if len(got) != 1 || got[0].Data.FleetBindingID != bindingID {
		t.Fatalf("expected 1 deduplicated event for %s, got %+v", bindingID, got)
	}
}
