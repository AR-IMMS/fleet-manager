// Command fleet-sim simulates N concurrent AR-IMMS Agents at the OpAMP
// and OTLP protocol layers using standard production enrollment endpoints.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/AR-IMMS/fleet-manager/cmd/fleet-sim/internal/agent"
	"github.com/AR-IMMS/fleet-manager/cmd/fleet-sim/internal/bootstrap"
	"github.com/AR-IMMS/fleet-manager/cmd/fleet-sim/internal/chaos"
	"github.com/AR-IMMS/fleet-manager/cmd/fleet-sim/internal/metrics"
	"github.com/AR-IMMS/fleet-manager/cmd/fleet-sim/internal/profile"
)

type options struct {
	count            int
	bootstrapMode    string
	nodeIDsRaw       string
	coreURL          string
	coreToken        string
	fleetHTTPURL     string
	opampURLOverride string
	otlpEndpoint     string
	fleetGRPCAddr    string
	fleetGRPCCert    string
	fleetGRPCKey     string
	fleetCAFile      string
	insecureTLS      bool
	profilePreset    string
	applyDelayRaw    string
	failRate         float64
	offlineRate      float64
	driftInterval    time.Duration
	spikeNode        string
	cleanupOnExit    bool
	seed             int64
}

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	opts, err := parseFlags(os.Args[1:], os.Getenv)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(0)
		}
		logger.Error("invalid flags", "error", err)
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, opts, logger); err != nil {
		logger.Error("fleet-sim exited with error", "error", err)
		os.Exit(1)
	}
}

func parseFlags(args []string, getenv func(string) string) (options, error) {
	var opts options
	fs := flag.NewFlagSet("fleet-sim", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	fs.IntVar(&opts.count, "count", 50, "Number of simulated Agent goroutines to spawn")
	fs.StringVar(&opts.bootstrapMode, "bootstrap-mode", "core", "Bootstrap mode: core or fleet-grpc")
	fs.StringVar(&opts.nodeIDsRaw, "node-ids", "", "Optional comma-separated existing Core/Fleet node IDs")
	fs.StringVar(&opts.coreURL, "core-url", "http://127.0.0.1:3000", "Core Backend base URL (for core bootstrap mode)")
	fs.StringVar(&opts.coreToken, "core-token", getenv("FLEET_SIM_CORE_TOKEN"), "Core Bearer token (or FLEET_SIM_CORE_TOKEN)")
	fs.StringVar(&opts.fleetHTTPURL, "fleet-http-url", "https://127.0.0.1:28082", "Fleet Manager public HTTP endpoint")
	fs.StringVar(&opts.opampURLOverride, "opamp-url-override", "", "Optional WSS URL override for OpAMP connections")
	fs.StringVar(&opts.otlpEndpoint, "otlp-endpoint", "http://127.0.0.1:4318/v1/metrics", "OTLP/HTTP Gateway endpoint (empty disables Data Plane emission)")
	fs.StringVar(&opts.fleetGRPCAddr, "fleet-grpc-addr", "127.0.0.1:9090", "Fleet Manager mTLS gRPC endpoint (for fleet-grpc mode)")
	fs.StringVar(&opts.fleetGRPCCert, "fleet-grpc-cert", "", "Client certificate path for Fleet gRPC mTLS")
	fs.StringVar(&opts.fleetGRPCKey, "fleet-grpc-key", "", "Client key path for Fleet gRPC mTLS")
	fs.StringVar(&opts.fleetCAFile, "fleet-ca-file", "", "Optional CA PEM bundle for Fleet HTTPS/WSS/gRPC TLS")
	fs.BoolVar(&opts.insecureTLS, "insecure-tls", false, "Skip TLS certificate verification for dev environments")
	fs.StringVar(&opts.profilePreset, "profile-preset", profile.PresetMixed, "Profile preset: mixed, linux-only, policy-conflict")
	fs.StringVar(&opts.applyDelayRaw, "apply-delay", "100ms..500ms", "Simulated config apply delay or range (e.g. 100ms..500ms)")
	fs.Float64Var(&opts.failRate, "fail-rate", 0.0, "Probability (0.0-1.0) of reporting RemoteConfigStatus_FAILED")
	fs.Float64Var(&opts.offlineRate, "offline-rate", 0.0, "Fraction (0.0-1.0) of nodes periodically dropping and reconnecting WSS")
	fs.DurationVar(&opts.driftInterval, "drift-interval", 0, "Interval at which nodes inject config hash drift (0 disables)")
	fs.StringVar(&opts.spikeNode, "spike-node", "", "Target node hostname or 1-based index to emit CPU spike 0.96")
	fs.BoolVar(&opts.cleanupOnExit, "cleanup-on-exit", false, "Unlink simulated Agents on exit")
	fs.Int64Var(&opts.seed, "seed", 0, "Optional deterministic RNG seed")

	if err := fs.Parse(args); err != nil {
		return options{}, err
	}
	if opts.count <= 0 {
		return options{}, fmt.Errorf("--count must be > 0")
	}
	if opts.bootstrapMode != "core" && opts.bootstrapMode != "fleet-grpc" {
		return options{}, fmt.Errorf("--bootstrap-mode must be core or fleet-grpc")
	}
	if err := (chaos.Config{
		FailRate:      opts.failRate,
		OfflineRate:   opts.offlineRate,
		DriftInterval: opts.driftInterval,
		SpikeNode:     opts.spikeNode,
	}).Validate(); err != nil {
		return options{}, err
	}
	return opts, nil
}

func parseDelayRange(raw string) (time.Duration, time.Duration, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, 0, nil
	}
	if left, right, ok := strings.Cut(trimmed, ".."); ok {
		minD, err := time.ParseDuration(strings.TrimSpace(left))
		if err != nil {
			return 0, 0, fmt.Errorf("parse min delay %q: %w", left, err)
		}
		maxD, err := time.ParseDuration(strings.TrimSpace(right))
		if err != nil {
			return 0, 0, fmt.Errorf("parse max delay %q: %w", right, err)
		}
		if maxD < minD {
			return 0, 0, fmt.Errorf("max apply delay %s < min %s", maxD, minD)
		}
		return minD, maxD, nil
	}
	single, err := time.ParseDuration(trimmed)
	if err != nil {
		return 0, 0, fmt.Errorf("parse apply delay %q: %w", trimmed, err)
	}
	return single, single, nil
}

func parseNodeIDs(raw string, count int) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return make([]string, count), nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	if len(out) < count {
		return nil, fmt.Errorf("--node-ids provided %d IDs, fewer than --count %d", len(out), count)
	}
	return out[:count], nil
}

func run(ctx context.Context, opts options, logger *slog.Logger) error {
	minDelay, maxDelay, err := parseDelayRange(opts.applyDelayRaw)
	if err != nil {
		return err
	}
	explicitNodeIDs, err := parseNodeIDs(opts.nodeIDsRaw, opts.count)
	if err != nil {
		return err
	}

	tlsCfg, err := bootstrap.BuildTLSConfig(opts.fleetCAFile, opts.insecureTLS)
	if err != nil {
		return err
	}
	httpTransport := &http.Transport{TLSClientConfig: tlsCfg}
	fleetHTTPClient := &http.Client{Timeout: 15 * time.Second, Transport: httpTransport}
	coreHTTPClient := &http.Client{Timeout: 15 * time.Second, Transport: httpTransport}

	var bs bootstrap.Bootstrapper
	switch opts.bootstrapMode {
	case "core":
		bs, err = bootstrap.NewCoreHTTPBootstrapper(opts.coreURL, opts.coreToken, opts.fleetHTTPURL, coreHTTPClient, fleetHTTPClient)
		if err != nil {
			return err
		}
	case "fleet-grpc":
		grpcBS, gErr := bootstrap.NewFleetGRPCBootstrapper(opts.fleetGRPCAddr, opts.fleetGRPCCert, opts.fleetGRPCKey, opts.fleetCAFile, opts.insecureTLS, opts.fleetHTTPURL, fleetHTTPClient, logger)
		if gErr != nil {
			return gErr
		}
		defer func() { _ = grpcBS.Close() }()
		bs = grpcBS
	}

	return runSimulation(ctx, opts, minDelay, maxDelay, explicitNodeIDs, bs, fleetHTTPClient, tlsCfg, logger)
}

func runSimulation(
	ctx context.Context,
	opts options,
	minDelay time.Duration,
	maxDelay time.Duration,
	explicitNodeIDs []string,
	bs bootstrap.Bootstrapper,
	otlpClient *http.Client,
	tlsCfg *tls.Config,
	logger *slog.Logger,
) error {
	baseSeed := opts.seed
	if baseSeed == 0 {
		baseSeed = time.Now().UnixNano()
	}

	chaosCfg := chaos.Config{
		FailRate:      opts.failRate,
		OfflineRate:   opts.offlineRate,
		DriftInterval: opts.driftInterval,
		SpikeNode:     opts.spikeNode,
	}
	metricSource := metrics.NewSyntheticSource(baseSeed, opts.spikeNode)

	logger.Info("bootstrapping simulated agents", "count", opts.count, "mode", opts.bootstrapMode, "preset", opts.profilePreset)
	sem := make(chan struct{}, 10)
	var mu sync.Mutex
	enrolledNodes := make([]bootstrap.EnrolledNode, 0, opts.count)
	agents := make([]*agent.SimulatedAgent, 0, opts.count)
	emitters := make([]*metrics.OTLPEmitter, 0, opts.count)
	var firstErr error

	var bootWG sync.WaitGroup
	for i := range opts.count {
		bootWG.Add(1)
		go func(idx int) {
			defer bootWG.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}

			rng := rand.New(rand.NewSource(baseSeed + int64(idx))) //nolint:gosec // Non-cryptographic simulation seed.
			p := profile.Generate(idx, opts.profilePreset, rng)
			node, bErr := bs.BootstrapNode(ctx, p, explicitNodeIDs[idx])
			if bErr != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = bErr
				}
				mu.Unlock()
				return
			}

			var emitter *metrics.OTLPEmitter
			var onConfig func([]byte)
			if strings.TrimSpace(opts.otlpEndpoint) != "" && node.OTLPToken != "" {
				emitter = metrics.NewOTLPEmitter(metrics.EmitterConfig{
					Endpoint:   opts.otlpEndpoint,
					Token:      node.OTLPToken,
					Profile:    node.Profile,
					Source:     metricSource,
					HTTPClient: otlpClient,
					Logger:     logger,
				})
				onConfig = emitter.ApplyRemoteConfig
			}

			simAgent, aErr := agent.New(agent.Config{
				Node:                  node,
				OpAMPURLOverride:      opts.opampURLOverride,
				TLSConfig:             tlsCfg,
				ApplyDelayMin:         minDelay,
				ApplyDelayMax:         maxDelay,
				Chaos:                 chaosCfg,
				OfflineEligible:       chaosCfg.IsOfflineEligible(idx, opts.count),
				OnRemoteConfigApplied: onConfig,
				Logger:                logger,
				RNG:                   rng,
			})
			if aErr != nil {
				if emitter != nil {
					emitter.Stop()
				}
				mu.Lock()
				if firstErr == nil {
					firstErr = aErr
				}
				mu.Unlock()
				return
			}
			if sErr := simAgent.Start(ctx); sErr != nil {
				if emitter != nil {
					emitter.Stop()
				}
				mu.Lock()
				if firstErr == nil {
					firstErr = sErr
				}
				mu.Unlock()
				return
			}

			mu.Lock()
			enrolledNodes = append(enrolledNodes, node)
			agents = append(agents, simAgent)
			if emitter != nil {
				emitters = append(emitters, emitter)
			}
			mu.Unlock()
		}(i)
	}
	bootWG.Wait()

	if firstErr != nil {
		cleanupAgents(agents, emitters, enrolledNodes, bs, opts.cleanupOnExit, logger)
		return firstErr
	}

	logger.Info("all simulated agents started", "started", len(agents), "otlp_emitters", len(emitters))
	<-ctx.Done()
	logger.Info("shutting down simulated agents", "count", len(agents))
	cleanupAgents(agents, emitters, enrolledNodes, bs, opts.cleanupOnExit, logger)
	return nil
}

func cleanupAgents(
	agents []*agent.SimulatedAgent,
	emitters []*metrics.OTLPEmitter,
	nodes []bootstrap.EnrolledNode,
	bs bootstrap.Bootstrapper,
	unlink bool,
	logger *slog.Logger,
) {
	for _, em := range emitters {
		em.Stop()
	}

	stopCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	for _, ag := range agents {
		wg.Add(1)
		go func(a *agent.SimulatedAgent) {
			defer wg.Done()
			if err := a.Stop(stopCtx); err != nil {
				logger.Warn("stop simulated agent", "error", err)
			}
		}(ag)
	}
	wg.Wait()

	if !unlink {
		return
	}
	logger.Info("cleaning up enrolled simulated nodes", "count", len(nodes))
	sem := make(chan struct{}, 10)
	var cleanWG sync.WaitGroup
	for _, node := range nodes {
		cleanWG.Add(1)
		go func(n bootstrap.EnrolledNode) {
			defer cleanWG.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if err := bs.CleanupNode(stopCtx, n); err != nil {
				logger.Warn("cleanup simulated node failed", "agent_id", n.AgentID, "error", err)
			}
		}(node)
	}
	cleanWG.Wait()
}
