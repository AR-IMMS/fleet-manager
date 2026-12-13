package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/cmd/fleet-sim/internal/bootstrap"
	"github.com/AR-IMMS/fleet-manager/cmd/fleet-sim/internal/metrics"
	"github.com/AR-IMMS/fleet-manager/cmd/fleet-sim/internal/profile"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/infrastructure/yamlparse"
	"github.com/open-telemetry/opamp-go/protobufs"
	"github.com/open-telemetry/opamp-go/server"
	servertypes "github.com/open-telemetry/opamp-go/server/types"
)

func TestParseFlagsAndHelpers(t *testing.T) {
	opts, err := parseFlags([]string{
		"--count", "10",
		"--bootstrap-mode", "core",
		"--bootstrap-config", "configs/host-metrics-default.yaml",
		"--config-dump-dir", "./sim-configs",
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
	if opts.count != 10 || opts.bootstrapMode != "core" || !opts.cleanupOnExit || opts.failRate != 0.2 || opts.spikeNode != "sim-node-001" {
		t.Fatalf("unexpected parsed opts: %+v", opts)
	}
	if opts.bootstrapConfig != "configs/host-metrics-default.yaml" || opts.configDumpDir != "./sim-configs" {
		t.Fatalf("unexpected bootstrap/dump opts: %+v", opts)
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
	if _, err := parseFlags([]string{"--bootstrap-mode", "fleet-grpc", "--bootstrap-config", "configs/host-metrics-default.yaml"}, func(string) string { return "" }); err == nil {
		t.Fatal("expected error when --bootstrap-config used with --bootstrap-mode fleet-grpc")
	}
	if _, err := parseFlags([]string{"--fail-rate", "1.5"}, func(string) string { return "" }); err == nil {
		t.Fatal("expected error for invalid fail-rate")
	}
}

type stubBootstrapper struct {
	cleaned         atomic.Int32
	nextIdx         atomic.Int32
	opampEndpoint   string
	mu              sync.Mutex
	createdRevYAML  string
	deployedRevID   string
	deployedTargets []string
	onDeploy        func(revYAML string)
}

func (s *stubBootstrapper) BootstrapNode(_ context.Context, p profile.AgentProfile, explicitNodeID string) (bootstrap.EnrolledNode, error) {
	nodeID := explicitNodeID
	if nodeID == "" {
		nodeID = "sim-node"
	}
	n := s.nextIdx.Add(1)
	endpoint := s.opampEndpoint
	if endpoint == "" {
		endpoint = "ws://127.0.0.1:1/v1/opamp"
	}
	return bootstrap.EnrolledNode{
		AgentID:       fmt.Sprintf("11111111-1111-4111-8111-%012d", n),
		NodeID:        nodeID,
		OpAMPToken:    "tok",
		OpAMPEndpoint: endpoint,
		Profile:       p,
	}, nil
}

func (s *stubBootstrapper) CleanupNode(context.Context, bootstrap.EnrolledNode) error {
	s.cleaned.Add(1)
	return nil
}

func (s *stubBootstrapper) CreateRevision(_ context.Context, rawYAML string, _ string) (string, error) {
	s.mu.Lock()
	s.createdRevYAML = rawYAML
	s.mu.Unlock()
	return "rev-bootstrap-1", nil
}

func (s *stubBootstrapper) CreateBulkDeployment(_ context.Context, revisionID string, agentIDs []string, _ bool) (string, error) {
	s.mu.Lock()
	s.deployedRevID = revisionID
	s.deployedTargets = append([]string(nil), agentIDs...)
	yamlCopy := s.createdRevYAML
	cb := s.onDeploy
	s.mu.Unlock()
	if cb != nil {
		cb(yamlCopy)
	}
	return "dep-bootstrap-1", nil
}

func TestRunSimulationStopsAndCleansUpOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	bs := &stubBootstrapper{}
	go func() {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if bs.nextIdx.Load() >= 3 {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		cancel()
	}()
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

type noopOpAMPServerLogger struct{}

func (noopOpAMPServerLogger) Debugf(context.Context, string, ...any) {}
func (noopOpAMPServerLogger) Errorf(context.Context, string, ...any) {}

func TestRunSimulationBootstrapConfigAndDumpCleanup(t *testing.T) {
	tmpDir := t.TempDir()
	cfgFile := filepath.Join(tmpDir, "bootstrap.yaml")
	bootstrapYAML := "receivers:\n  host_metrics:\n    collection_interval: 15s\n"
	if err := os.WriteFile(cfgFile, []byte(bootstrapYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	dumpDir := filepath.Join(tmpDir, "dump")

	var mu sync.Mutex
	var conns []servertypes.Connection
	var connUIDs [][]byte
	dumpedCh := make(chan struct{}, 1)

	srv := server.New(noopOpAMPServerLogger{})
	attach, connCtx, err := srv.Attach(server.Settings{
		Callbacks: servertypes.Callbacks{
			OnConnecting: func(_ *http.Request) servertypes.ConnectionResponse {
				return servertypes.ConnectionResponse{
					Accept: true,
					ConnectionCallbacks: servertypes.ConnectionCallbacks{
						OnMessage: func(_ context.Context, c servertypes.Connection, msg *protobufs.AgentToServer) *protobufs.ServerToAgent {
							mu.Lock()
							if !slices.ContainsFunc(conns, func(existing servertypes.Connection) bool { return existing == c }) {
								conns = append(conns, c)
								connUIDs = append(connUIDs, append([]byte(nil), msg.GetInstanceUid()...))
							}
							mu.Unlock()
							if st := msg.GetRemoteConfigStatus(); st != nil && st.GetStatus() == protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED {
								if _, err := os.Stat(filepath.Join(dumpDir, "sim-node-001", "config.yaml")); err == nil {
									if _, err2 := os.Stat(filepath.Join(dumpDir, "sim-node-002", "config.yaml")); err2 == nil {
										select {
										case dumpedCh <- struct{}{}:
										default:
										}
									}
								}
							}
							return &protobufs.ServerToAgent{
								InstanceUid: msg.GetInstanceUid(),
								Capabilities: uint64(
									protobufs.ServerCapabilities_ServerCapabilities_AcceptsStatus |
										protobufs.ServerCapabilities_ServerCapabilities_OffersRemoteConfig |
										protobufs.ServerCapabilities_ServerCapabilities_AcceptsEffectiveConfig,
								),
							}
						},
					},
				}
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	httpSrv := httptest.NewUnstartedServer(http.HandlerFunc(attach))
	httpSrv.Config.ConnContext = connCtx
	httpSrv.Start()
	defer httpSrv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	bs := &stubBootstrapper{
		opampEndpoint: "ws" + strings.TrimPrefix(httpSrv.URL, "http"),
		onDeploy: func(revYAML string) {
			sum := sha256.Sum256([]byte(revYAML))
			mu.Lock()
			defer mu.Unlock()
			for i, c := range conns {
				_ = c.Send(ctx, &protobufs.ServerToAgent{
					InstanceUid: connUIDs[i],
					RemoteConfig: &protobufs.AgentRemoteConfig{
						ConfigHash: sum[:],
						Config: &protobufs.AgentConfigMap{
							ConfigMap: map[string]*protobufs.AgentConfigObject{
								"": {Body: []byte(revYAML), ContentType: "text/yaml"},
							},
						},
					},
				})
			}
		},
	}

	opts := options{
		count:           2,
		bootstrapMode:   "core",
		profilePreset:   profile.PresetLinuxOnly,
		bootstrapConfig: cfgFile,
		configDumpDir:   dumpDir,
		cleanupOnExit:   true,
		seed:            11,
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- runSimulation(ctx, opts, 0, 0, make([]string, 2), bs, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()

	// Poll briefly until both dumped config files appear on disk, then cancel.
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		b1, err1 := os.ReadFile(filepath.Join(dumpDir, "sim-node-001", "config.yaml"))
		b2, err2 := os.ReadFile(filepath.Join(dumpDir, "sim-node-002", "config.yaml"))
		if err1 == nil && err2 == nil && string(b1) == bootstrapYAML && string(b2) == bootstrapYAML {
			break
		}
		select {
		case <-dumpedCh:
		case <-time.After(50 * time.Millisecond):
		}
	}

	b1, err1 := os.ReadFile(filepath.Join(dumpDir, "sim-node-001", "config.yaml"))
	b2, err2 := os.ReadFile(filepath.Join(dumpDir, "sim-node-002", "config.yaml"))
	if err1 != nil || err2 != nil || string(b1) != bootstrapYAML || string(b2) != bootstrapYAML {
		cancel()
		runErr := <-errCh
		t.Fatalf("expected dumped configs for both hosts, err1=%v err2=%v runErr=%v", err1, err2, runErr)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("runSimulation() error = %v", err)
	}

	bs.mu.Lock()
	gotRev := bs.createdRevYAML
	gotDepRev := bs.deployedRevID
	gotTargets := append([]string(nil), bs.deployedTargets...)
	bs.mu.Unlock()
	if gotRev != bootstrapYAML || gotDepRev != "rev-bootstrap-1" || len(gotTargets) != 2 {
		t.Fatalf("unexpected deploy state: rev=%q depRev=%q targets=%v", gotRev, gotDepRev, gotTargets)
	}
	if _, err := os.Stat(dumpDir); !os.IsNotExist(err) {
		t.Fatalf("expected cleanup-on-exit to remove %q, stat err=%v", dumpDir, err)
	}
}

func TestConfigDumpAtomicOverwriteAndGuards(t *testing.T) {
	base := t.TempDir()
	dumpDir := filepath.Join(base, "configs")

	if err := writeAgentConfig(dumpDir, "sim-node-001", []byte("v1\n")); err != nil {
		t.Fatalf("writeAgentConfig(v1) error = %v", err)
	}
	if err := writeAgentConfig(dumpDir, "sim-node-001", []byte("v2-rollback\n")); err != nil {
		t.Fatalf("writeAgentConfig(v2) error = %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dumpDir, "sim-node-001", "config.yaml"))
	if err != nil || string(got) != "v2-rollback\n" {
		t.Fatalf("config.yaml = %q, err=%v", string(got), err)
	}

	if err := writeAgentConfig(dumpDir, "../escape", []byte("bad")); err == nil {
		t.Fatal("expected error for unsafe hostname")
	}
	if err := cleanupConfigDumpDir("."); err == nil {
		t.Fatal("expected error removing dot directory")
	}
	if err := cleanupConfigDumpDir(dumpDir); err != nil {
		t.Fatalf("cleanupConfigDumpDir() error = %v", err)
	}
	if _, err := os.Stat(dumpDir); !os.IsNotExist(err) {
		t.Fatalf("expected %q removed", dumpDir)
	}
}

func TestSampleHostMetricsConfigPassesSecretGuardAndConfigWatch(t *testing.T) {
	rawBytes, err := os.ReadFile(filepath.Join("configs", "host-metrics-default.yaml"))
	if err != nil {
		t.Fatalf("read sample config: %v", err)
	}

	envVars, err := yamlparse.NewSecretGuard().Check(string(rawBytes))
	if err != nil {
		t.Fatalf("SecretGuard rejected sample config: %v", err)
	}
	wantEnv := []string{"AR_IMMS_OTLP_CA_FILE", "AR_IMMS_OTLP_TOKEN_FILE", "OTEL_GATEWAY_ENDPOINT"}
	if !slices.Equal(envVars, wantEnv) {
		t.Fatalf("SecretGuard env vars = %v, want %v", envVars, wantEnv)
	}

	directive := metrics.ParseHostMetricsConfig(rawBytes)
	if !directive.Enabled || directive.CollectionInterval != 15*time.Second {
		t.Fatalf("ParseHostMetricsConfig = %+v, want Enabled=true CollectionInterval=15s", directive)
	}
}
