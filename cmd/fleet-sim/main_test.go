package main

import (
	"context"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/cmd/fleet-sim/internal/bootstrap"
	"github.com/AR-IMMS/fleet-manager/cmd/fleet-sim/internal/profile"
)

func TestParseFlagsAndHelpers(t *testing.T) {
	opts, err := parseFlags([]string{
		"--count", "10",
		"--bootstrap-mode", "fleet-grpc",
		"--node-ids", "n1,n2,n3",
		"--apply-delay", "50ms..150ms",
		"--fail-rate", "0.2",
		"--offline-rate", "0.1",
		"--drift-interval", "30s",
		"--spike-node", "sim-node-001",
		"--cleanup-on-exit",
	}, func(string) string { return "" })
	if err != nil {
		t.Fatalf("parseFlags() error = %v", err)
	}
	if opts.count != 10 || opts.bootstrapMode != "fleet-grpc" || !opts.cleanupOnExit || opts.failRate != 0.2 || opts.spikeNode != "sim-node-001" {
		t.Fatalf("unexpected parsed opts: %+v", opts)
	}

	minD, maxD, err := parseDelayRange(opts.applyDelayRaw)
	if err != nil || minD != 50*time.Millisecond || maxD != 150*time.Millisecond {
		t.Fatalf("parseDelayRange() = %v..%v, err=%v", minD, maxD, err)
	}

	ids, err := parseNodeIDs(opts.nodeIDsRaw, 2)
	if err != nil || len(ids) != 2 || ids[0] != "n1" || ids[1] != "n2" {
		t.Fatalf("parseNodeIDs() = %v, err=%v", ids, err)
	}

	if _, err := parseNodeIDs("only-one", 2); err == nil {
		t.Fatal("expected error when fewer node IDs than count")
	}
	if _, err := parseFlags([]string{"--bootstrap-mode", "invalid"}, func(string) string { return "" }); err == nil {
		t.Fatal("expected error for invalid bootstrap-mode")
	}
	if _, err := parseFlags([]string{"--fail-rate", "1.5"}, func(string) string { return "" }); err == nil {
		t.Fatal("expected error for invalid fail-rate")
	}
}

type stubBootstrapper struct {
	cleaned atomic.Int32
}

func (s *stubBootstrapper) BootstrapNode(_ context.Context, p profile.AgentProfile, explicitNodeID string) (bootstrap.EnrolledNode, error) {
	nodeID := explicitNodeID
	if nodeID == "" {
		nodeID = "sim-node"
	}
	return bootstrap.EnrolledNode{
		AgentID:       "11111111-1111-4111-8111-111111111111",
		NodeID:        nodeID,
		OpAMPToken:    "tok",
		OpAMPEndpoint: "ws://127.0.0.1:1/v1/opamp",
		Profile:       p,
	}, nil
}

func (s *stubBootstrapper) CleanupNode(context.Context, bootstrap.EnrolledNode) error {
	s.cleaned.Add(1)
	return nil
}

func TestRunSimulationStopsAndCleansUpOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()

	bs := &stubBootstrapper{}
	opts := options{
		count:         3,
		bootstrapMode: "core",
		profilePreset: profile.PresetLinuxOnly,
		cleanupOnExit: true,
		seed:          7,
	}
	err := runSimulation(ctx, opts, 0, 0, make([]string, 3), bs, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("runSimulation() error = %v", err)
	}
	if bs.cleaned.Load() != 3 {
		t.Fatalf("cleaned nodes = %d, want 3", bs.cleaned.Load())
	}
}
