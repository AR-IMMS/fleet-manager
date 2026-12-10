// Package agent implements the simulated OpAMP WebSocket client state machine
// for fleet-sim, handling RemoteConfig convergence, Restart commands, and chaos.
package agent

import (
	"context"
	"crypto/tls"
	"fmt"
	"log/slog"
	"math/rand"
	"net/http"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AR-IMMS/fleet-manager/cmd/fleet-sim/internal/bootstrap"
	"github.com/AR-IMMS/fleet-manager/cmd/fleet-sim/internal/chaos"
	"github.com/AR-IMMS/fleet-manager/cmd/fleet-sim/internal/profile"
	"github.com/google/uuid"
	"github.com/open-telemetry/opamp-go/client"
	"github.com/open-telemetry/opamp-go/client/types"
	"github.com/open-telemetry/opamp-go/protobufs"
)

// Config configures one SimulatedAgent instance.
type Config struct {
	Node                  bootstrap.EnrolledNode
	OpAMPURLOverride      string
	TLSConfig             *tls.Config
	ApplyDelayMin         time.Duration
	ApplyDelayMax         time.Duration
	HeartbeatInterval     time.Duration
	Chaos                 chaos.Config
	OfflineEligible       bool
	OnRemoteConfigApplied func(rawYAML []byte)
	Logger                *slog.Logger
	RNG                   *rand.Rand
}

// SimulatedAgent manages a single OpAMP WebSocket session for one simulated node.
type SimulatedAgent struct {
	cfg         Config
	chaosCfg    chaos.Config
	instanceUID types.InstanceUid
	logger      *slog.Logger

	mu              sync.Mutex
	opampClient     client.OpAMPClient
	effectiveConfig *protobufs.AgentConfigMap
	startNano       uint64
	rng             *rand.Rand
	runCancel       context.CancelFunc

	wg        sync.WaitGroup
	connected atomic.Bool
	applied   atomic.Uint64
	failed    atomic.Uint64
	restarted atomic.Uint64
}

// New constructs a SimulatedAgent ready to connect via Start.
func New(cfg Config) (*SimulatedAgent, error) {
	if cfg.Node.OpAMPToken == "" {
		return nil, fmt.Errorf("agent %s missing OpAMP bearer token", cfg.Node.AgentID)
	}
	endpoint := cfg.OpAMPURLOverride
	if endpoint == "" {
		endpoint = cfg.Node.OpAMPEndpoint
	}
	if endpoint == "" {
		return nil, fmt.Errorf("agent %s missing OpAMP endpoint", cfg.Node.AgentID)
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	rng := cfg.RNG
	if rng == nil {
		rng = rand.New(rand.NewSource(time.Now().UnixNano())) //nolint:gosec // Non-cryptographic jitter for simulation.
	}

	return &SimulatedAgent{
		cfg:         cfg,
		chaosCfg:    cfg.Chaos.Normalized(),
		instanceUID: types.InstanceUid(uuid.New()),
		logger:      logger.With("agent_id", cfg.Node.AgentID, "host", cfg.Node.Profile.Hostname),
		startNano:   uint64(time.Now().UTC().UnixNano()), //nolint:gosec // Current UTC timestamp is always non-negative.
		rng:         rng,
	}, nil
}

// Start connects the OpAMP client and maintains its WebSocket session until Stop.
func (a *SimulatedAgent) Start(ctx context.Context) error {
	runCtx, runCancel := context.WithCancel(ctx) //nolint:gosec // Cancelled deterministically in Stop().
	a.mu.Lock()
	a.runCancel = runCancel
	a.mu.Unlock()

	if err := a.startClient(runCtx); err != nil {
		runCancel()
		return err
	}

	if a.chaosCfg.DriftInterval > 0 {
		a.wg.Add(1)
		go func() {
			defer a.wg.Done()
			a.runDriftLoop(runCtx)
		}()
	}
	if a.cfg.OfflineEligible && a.chaosCfg.OfflineRate > 0 {
		a.wg.Add(1)
		go func() {
			defer a.wg.Done()
			a.runOfflineLoop(runCtx)
		}()
	}
	return nil
}

// Stop gracefully shuts down the OpAMP WebSocket session and chaos loops.
func (a *SimulatedAgent) Stop(ctx context.Context) error {
	a.connected.Store(false)
	a.mu.Lock()
	cancel := a.runCancel
	a.runCancel = nil
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	a.wg.Wait()

	return a.stopClient(ctx)
}

// IsConnected reports whether the OpAMP WebSocket session is currently connected.
func (a *SimulatedAgent) IsConnected() bool {
	return a.connected.Load()
}

// AppliedCount returns how many remote configurations have converged to APPLIED.
func (a *SimulatedAgent) AppliedCount() uint64 {
	return a.applied.Load()
}

// FailedCount returns how many remote configurations were rejected by chaos fail-rate.
func (a *SimulatedAgent) FailedCount() uint64 {
	return a.failed.Load()
}

// RestartCount returns how many Restart commands have been executed.
func (a *SimulatedAgent) RestartCount() uint64 {
	return a.restarted.Load()
}

func (a *SimulatedAgent) startClient(ctx context.Context) error {
	endpoint := a.cfg.OpAMPURLOverride
	if endpoint == "" {
		endpoint = a.cfg.Node.OpAMPEndpoint
	}

	c := client.NewWebSocket(slogOpAMPLogger{logger: a.logger})
	if err := c.SetAgentDescription(profile.BuildAgentDescription(a.cfg.Node.Profile)); err != nil {
		return fmt.Errorf("set agent description: %w", err)
	}
	if err := c.SetAvailableComponents(profile.BuildAvailableComponents()); err != nil {
		return fmt.Errorf("set available components: %w", err)
	}

	a.mu.Lock()
	startNano := a.startNano
	a.mu.Unlock()
	if err := c.SetHealth(&protobufs.ComponentHealth{
		Healthy:           true,
		StartTimeUnixNano: startNano,
	}); err != nil {
		return fmt.Errorf("set initial health: %w", err)
	}

	caps := protobufs.AgentCapabilities_AgentCapabilities_ReportsStatus |
		protobufs.AgentCapabilities_AgentCapabilities_AcceptsRemoteConfig |
		protobufs.AgentCapabilities_AgentCapabilities_ReportsEffectiveConfig |
		protobufs.AgentCapabilities_AgentCapabilities_ReportsRemoteConfig |
		protobufs.AgentCapabilities_AgentCapabilities_ReportsHealth |
		protobufs.AgentCapabilities_AgentCapabilities_ReportsHeartbeat |
		protobufs.AgentCapabilities_AgentCapabilities_ReportsAvailableComponents |
		protobufs.AgentCapabilities_AgentCapabilities_AcceptsRestartCommand
	if err := c.SetCapabilities(&caps); err != nil {
		return fmt.Errorf("set capabilities: %w", err)
	}

	settings := types.StartSettings{
		OpAMPServerURL: endpoint,
		Header: http.Header{
			"Authorization": []string{"Bearer " + a.cfg.Node.OpAMPToken},
		},
		TLSConfig:         a.cfg.TLSConfig,
		InstanceUid:       a.instanceUID,
		HeartbeatInterval: optionalDuration(a.cfg.HeartbeatInterval),
		Callbacks: types.Callbacks{
			OnConnect: func(_ context.Context) {
				a.connected.Store(true)
			},
			OnConnectFailed: func(_ context.Context, err error) {
				a.connected.Store(false)
				a.logger.Warn("OpAMP connect failed", "error", err)
			},
			OnError: func(_ context.Context, err *protobufs.ServerErrorResponse) {
				a.logger.Warn("OpAMP server error", "error", err.GetErrorMessage())
			},
			OnMessage:          a.handleMessage,
			GetEffectiveConfig: a.getEffectiveConfig,
			OnCommand:          a.handleCommand,
		},
	}

	a.mu.Lock()
	a.opampClient = c
	a.mu.Unlock()

	if err := c.Start(ctx, settings); err != nil {
		return fmt.Errorf("start OpAMP WebSocket client: %w", err)
	}
	return nil
}

func (a *SimulatedAgent) stopClient(ctx context.Context) error {
	a.connected.Store(false)
	a.mu.Lock()
	c := a.opampClient
	a.opampClient = nil
	a.mu.Unlock()
	if c == nil {
		return nil
	}
	return c.Stop(ctx)
}

func (a *SimulatedAgent) currentClient() client.OpAMPClient {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.opampClient
}

func (a *SimulatedAgent) handleMessage(ctx context.Context, msg *types.MessageData) {
	if msg == nil || msg.RemoteConfig == nil {
		return
	}
	c := a.currentClient()
	if c == nil {
		return
	}

	hash := append([]byte(nil), msg.RemoteConfig.GetConfigHash()...)
	if err := c.SetRemoteConfigStatus(&protobufs.RemoteConfigStatus{
		LastRemoteConfigHash: hash,
		Status:               protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLYING,
	}); err != nil {
		a.logger.Warn("report APPLYING status failed", "error", err)
	}

	if delay := a.nextApplyDelay(); delay > 0 {
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}

	if a.shouldFailApply() {
		if err := c.SetRemoteConfigStatus(&protobufs.RemoteConfigStatus{
			LastRemoteConfigHash: hash,
			Status:               protobufs.RemoteConfigStatuses_RemoteConfigStatuses_FAILED,
			ErrorMessage:         "simulated chaos apply failure",
		}); err != nil {
			a.logger.Warn("report FAILED status failed", "error", err)
		}
		a.failed.Add(1)
		return
	}

	cloned := cloneConfigMap(msg.RemoteConfig.GetConfig())
	a.mu.Lock()
	a.effectiveConfig = cloned
	startNano := a.startNano
	a.mu.Unlock()

	if err := c.UpdateEffectiveConfig(ctx); err != nil {
		a.logger.Warn("update effective config failed", "error", err)
	}
	if err := c.SetRemoteConfigStatus(&protobufs.RemoteConfigStatus{
		LastRemoteConfigHash: hash,
		Status:               protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED,
	}); err != nil {
		a.logger.Warn("report APPLIED status failed", "error", err)
	}
	if err := c.SetHealth(&protobufs.ComponentHealth{
		Healthy:           true,
		StartTimeUnixNano: startNano,
	}); err != nil {
		a.logger.Warn("report post-config health failed", "error", err)
	}

	a.applied.Add(1)
	if a.cfg.OnRemoteConfigApplied != nil {
		a.cfg.OnRemoteConfigApplied(extractPrimaryYAML(cloned))
	}
}

func (a *SimulatedAgent) handleCommand(_ context.Context, cmd *protobufs.ServerToAgentCommand) error {
	if cmd == nil || cmd.GetType() != protobufs.CommandType_CommandType_Restart {
		return nil
	}
	c := a.currentClient()
	if c == nil {
		return nil
	}
	a.mu.Lock()
	next := uint64(time.Now().UTC().UnixNano()) //nolint:gosec // Current UTC timestamp is always non-negative.
	if next <= a.startNano {
		next = a.startNano + 1
	}
	a.startNano = next
	a.mu.Unlock()

	if err := c.SetHealth(&protobufs.ComponentHealth{
		Healthy:           true,
		StartTimeUnixNano: next,
	}); err != nil {
		return fmt.Errorf("update health after restart: %w", err)
	}
	a.restarted.Add(1)
	return nil
}

func (a *SimulatedAgent) getEffectiveConfig(_ context.Context) (*protobufs.EffectiveConfig, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return &protobufs.EffectiveConfig{
		ConfigMap: cloneConfigMap(a.effectiveConfig),
	}, nil
}

func (a *SimulatedAgent) runDriftLoop(ctx context.Context) {
	ticker := time.NewTicker(a.chaosCfg.DriftInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			c := a.currentClient()
			if c == nil {
				continue
			}
			a.mu.Lock()
			if a.effectiveConfig == nil || len(a.effectiveConfig.GetConfigMap()) == 0 {
				a.mu.Unlock()
				continue
			}
			drifted := cloneConfigMap(a.effectiveConfig)
			injectConfigDrift(drifted, now)
			a.effectiveConfig = drifted
			a.mu.Unlock()

			if err := c.UpdateEffectiveConfig(ctx); err != nil {
				a.logger.Debug("chaos drift UpdateEffectiveConfig failed", "error", err)
			}
		}
	}
}

func (a *SimulatedAgent) runOfflineLoop(ctx context.Context) {
	ticker := time.NewTicker(a.chaosCfg.OfflineInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			stopCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			_ = a.stopClient(stopCtx)
			cancel()

			timer := time.NewTimer(a.chaosCfg.OfflineDuration)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			if err := a.startClient(ctx); err != nil && ctx.Err() == nil {
				a.logger.Warn("reconnect after offline churn failed", "error", err)
			}
		}
	}
}

func injectConfigDrift(cfgMap *protobufs.AgentConfigMap, now time.Time) {
	if cfgMap == nil {
		return
	}
	marker := fmt.Appendf(nil, "\n# chaos-drift-%d\n", now.UnixNano())
	for k, obj := range cfgMap.GetConfigMap() {
		if obj == nil {
			continue
		}
		if k == "" || len(cfgMap.GetConfigMap()) == 1 {
			obj.Body = append(append([]byte(nil), obj.GetBody()...), marker...)
			return
		}
	}
}

func (a *SimulatedAgent) shouldFailApply() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.chaosCfg.ShouldFailApply(a.rng)
}

func (a *SimulatedAgent) nextApplyDelay() time.Duration {
	minDelay := a.cfg.ApplyDelayMin
	maxDelay := a.cfg.ApplyDelayMax
	if maxDelay <= 0 && minDelay <= 0 {
		return 0
	}
	if maxDelay <= minDelay {
		return minDelay
	}
	a.mu.Lock()
	delta := a.rng.Int63n(int64(maxDelay - minDelay + 1))
	a.mu.Unlock()
	return minDelay + time.Duration(delta)
}

func cloneConfigMap(src *protobufs.AgentConfigMap) *protobufs.AgentConfigMap {
	if src == nil {
		return &protobufs.AgentConfigMap{ConfigMap: map[string]*protobufs.AgentConfigObject{}}
	}
	out := make(map[string]*protobufs.AgentConfigObject, len(src.GetConfigMap()))
	for k, v := range src.GetConfigMap() {
		if v == nil {
			continue
		}
		out[k] = &protobufs.AgentConfigObject{
			Body:        append([]byte(nil), v.GetBody()...),
			ContentType: v.GetContentType(),
		}
	}
	return &protobufs.AgentConfigMap{ConfigMap: out}
}

func extractPrimaryYAML(cfgMap *protobufs.AgentConfigMap) []byte {
	if cfgMap == nil || len(cfgMap.GetConfigMap()) == 0 {
		return nil
	}
	if primary, ok := cfgMap.GetConfigMap()[""]; ok && primary != nil && len(primary.GetBody()) > 0 {
		return append([]byte(nil), primary.GetBody()...)
	}
	keys := make([]string, 0, len(cfgMap.GetConfigMap()))
	for k := range cfgMap.GetConfigMap() {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if f := cfgMap.GetConfigMap()[k]; f != nil && len(f.GetBody()) > 0 {
			return append([]byte(nil), f.GetBody()...)
		}
	}
	return nil
}

func optionalDuration(d time.Duration) *time.Duration {
	if d <= 0 {
		return nil
	}
	copyVal := d
	return &copyVal
}

type slogOpAMPLogger struct {
	logger *slog.Logger
}

func (l slogOpAMPLogger) Debugf(_ context.Context, format string, v ...any) {
	l.logger.Debug(fmt.Sprintf(format, v...))
}

func (l slogOpAMPLogger) Errorf(_ context.Context, format string, v ...any) {
	l.logger.Error(fmt.Sprintf(format, v...))
}
