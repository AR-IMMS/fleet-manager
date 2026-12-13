package nats_test

import (
	"context"
	"os"
	"testing"
	"time"

	platformnats "github.com/AR-IMMS/fleet-manager/internal/platform/nats"
	"github.com/nats-io/nats.go/jetstream"
)

func TestClientConnectAndEnsureStreams_LiveNATS(t *testing.T) {
	url := os.Getenv("FLEET_NATS_URL")
	if url == "" {
		t.Skip("set FLEET_NATS_URL to run live NATS stream verification")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	client, err := platformnats.Connect(ctx, platformnats.Options{
		URL:            url,
		Name:           "fleet-manager-test",
		ConnectTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer func() { _ = client.Close(context.Background()) }()

	if err := client.Ping(ctx); err != nil {
		t.Fatalf("Ping: %v", err)
	}

	eventsInfo, err := client.JetStream().Stream(ctx, platformnats.StreamEvents)
	if err != nil {
		t.Fatalf("Stream(%s): %v", platformnats.StreamEvents, err)
	}
	eventsCfg := eventsInfo.CachedInfo().Config
	if eventsCfg.Retention != jetstream.LimitsPolicy {
		t.Fatalf("expected LimitsPolicy on %s, got %v", platformnats.StreamEvents, eventsCfg.Retention)
	}
	if eventsCfg.Duplicates != 2*time.Minute {
		t.Fatalf("expected 2m duplicate window on %s, got %v", platformnats.StreamEvents, eventsCfg.Duplicates)
	}

	commandsInfo, err := client.JetStream().Stream(ctx, platformnats.StreamCommands)
	if err != nil {
		t.Fatalf("Stream(%s): %v", platformnats.StreamCommands, err)
	}
	commandsCfg := commandsInfo.CachedInfo().Config
	if commandsCfg.Retention != jetstream.WorkQueuePolicy {
		t.Fatalf("expected WorkQueuePolicy on %s, got %v", platformnats.StreamCommands, commandsCfg.Retention)
	}
}
