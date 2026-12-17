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

func TestLeaderElector_LiveNATS_Failover(t *testing.T) {
	url := os.Getenv("FLEET_NATS_URL")
	if url == "" {
		t.Skip("set FLEET_NATS_URL to run live NATS leader election verification")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	client, err := platformnats.Connect(ctx, platformnats.Options{
		URL:            url,
		Name:           "fleet-manager-leader-test",
		ConnectTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer func() { _ = client.Close(context.Background()) }()

	opts := platformnats.LeaderElectorOptions{
		Bucket:        "fleet_leaders_test",
		Key:           "test-sweeper",
		TTL:           3 * time.Second,
		RenewInterval: 200 * time.Millisecond,
		Replicas:      1,
	}
	opts1 := opts
	opts1.ReplicaID = "node-1"
	opts2 := opts
	opts2.ReplicaID = "node-2"

	l1, err := platformnats.NewLeaderElector(ctx, client.JetStream(), opts1, nil)
	if err != nil {
		t.Fatalf("NewLeaderElector(1): %v", err)
	}
	l2, err := platformnats.NewLeaderElector(ctx, client.JetStream(), opts2, nil)
	if err != nil {
		t.Fatalf("NewLeaderElector(2): %v", err)
	}
	l1.Start(ctx)
	l2.Start(ctx)
	defer func() {
		_ = l1.Stop(context.Background())
		_ = l2.Stop(context.Background())
	}()

	if l1.IsLeader() && l2.IsLeader() {
		t.Fatal("both replicas became leader simultaneously")
	}
	if !l1.IsLeader() && !l2.IsLeader() {
		t.Fatal("neither replica became leader")
	}

	leader, follower := l1, l2
	if l2.IsLeader() {
		leader, follower = l2, l1
	}
	if err := leader.Stop(ctx); err != nil {
		t.Fatalf("Stop(leader): %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if follower.IsLeader() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("follower did not acquire leadership after leader stopped")
}
