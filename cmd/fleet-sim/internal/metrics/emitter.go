package metrics

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AR-IMMS/fleet-manager/cmd/fleet-sim/internal/profile"
	otlpcollectormetricsv1 "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	otlpcommonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	otlpmetricsv1 "go.opentelemetry.io/proto/otlp/metrics/v1"
	otlpresourcev1 "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/proto"
)

// EmitterConfig configures an OTLP/HTTP protobuf metrics emitter for one node.
type EmitterConfig struct {
	Endpoint   string
	Token      string
	Profile    profile.AgentProfile
	Source     MetricSource
	HTTPClient *http.Client
	Logger     *slog.Logger
}

// OTLPEmitter emits OTLP/HTTP protobuf metrics only when enabled by $REMOTE_CONFIG.
type OTLPEmitter struct {
	cfg    EmitterConfig
	attrs  []*otlpcommonv1.KeyValue
	logger *slog.Logger

	mu      sync.Mutex
	cancel  context.CancelFunc
	done    chan struct{}
	revoked atomic.Bool
	emitted atomic.Uint64
}

// NewOTLPEmitter constructs an idle OTLPEmitter (no emission until ApplyRemoteConfig).
func NewOTLPEmitter(cfg EmitterConfig) *OTLPEmitter {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = http.DefaultClient
	}
	return &OTLPEmitter{
		cfg:    cfg,
		attrs:  buildResourceAttributes(cfg.Profile),
		logger: logger.With("host", cfg.Profile.Hostname),
	}
}

// ApplyRemoteConfig parses rawYAML and starts, updates, or stops OTLP metric emission.
func (e *OTLPEmitter) ApplyRemoteConfig(rawYAML []byte) {
	if strings.TrimSpace(e.cfg.Endpoint) == "" || strings.TrimSpace(e.cfg.Token) == "" || e.cfg.Source == nil {
		return
	}
	if e.revoked.Load() {
		return
	}

	directive := ParseHostMetricsConfig(rawYAML)
	e.stopLoop()
	if !directive.Enabled {
		return
	}

	loopCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	e.mu.Lock()
	e.cancel = cancel
	e.done = done
	e.mu.Unlock()

	go e.runLoop(loopCtx, done, directive.CollectionInterval)
}

// Stop halts any active emission goroutine and waits for it to exit.
func (e *OTLPEmitter) Stop() {
	e.stopLoop()
}

// EmittedCount returns the number of successfully sent OTLP metric batches.
func (e *OTLPEmitter) EmittedCount() uint64 {
	return e.emitted.Load()
}

// IsRevoked reports whether the OTLP Gateway rejected this emitter's token with 401/403.
func (e *OTLPEmitter) IsRevoked() bool {
	return e.revoked.Load()
}

// EmitOnce builds and posts a single ExportMetricsServiceRequest protobuf batch.
func (e *OTLPEmitter) EmitOnce(ctx context.Context, now time.Time) error {
	if e.revoked.Load() {
		return fmt.Errorf("otlp emitter revoked")
	}
	sample, ok := e.cfg.Source.Sample(e.cfg.Profile.Hostname, now)
	if !ok {
		return nil
	}

	payload, err := e.buildProtobufPayload(sample, now)
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.cfg.Endpoint, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("build OTLP request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-protobuf")
	req.Header.Set("Authorization", "Bearer "+e.cfg.Token)

	resp, err := e.cfg.HTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("post OTLP metrics: %w", err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		e.revoked.Store(true)
		e.logger.Warn("OTLP credential rejected; halting emitter", "status", resp.StatusCode)
		return fmt.Errorf("otlp unauthorized (%d)", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("otlp gateway returned status %d", resp.StatusCode)
	}
	e.emitted.Add(1)
	return nil
}

func (e *OTLPEmitter) runLoop(ctx context.Context, done chan struct{}, interval time.Duration) {
	defer close(done)
	if interval <= 0 {
		interval = defaultCollectionInterval
	}
	if err := e.EmitOnce(ctx, time.Now().UTC()); err != nil && e.revoked.Load() {
		return
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if err := e.EmitOnce(ctx, now.UTC()); err != nil {
				if e.revoked.Load() {
					return
				}
				e.logger.Debug("OTLP metric export failed", "error", err)
			}
		}
	}
}

func (e *OTLPEmitter) stopLoop() {
	e.mu.Lock()
	cancel := e.cancel
	done := e.done
	e.cancel = nil
	e.done = nil
	e.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (e *OTLPEmitter) buildProtobufPayload(sample HostSample, now time.Time) ([]byte, error) {
	ts := uint64(now.UTC().UnixNano()) //nolint:gosec // Current UTC timestamp is always non-negative.
	req := &otlpcollectormetricsv1.ExportMetricsServiceRequest{
		ResourceMetrics: []*otlpmetricsv1.ResourceMetrics{
			{
				Resource: &otlpresourcev1.Resource{
					Attributes: e.attrs,
				},
				ScopeMetrics: []*otlpmetricsv1.ScopeMetrics{
					{
						Scope: &otlpcommonv1.InstrumentationScope{
							Name:    "ar-imms-fleet-sim",
							Version: "0.1.0",
						},
						Metrics: []*otlpmetricsv1.Metric{
							gaugeMetric("system.cpu.utilization", "1", ts, sample.CPUUtilization),
							gaugeMetric("system.memory.utilization", "1", ts, sample.MemoryUtilization),
							gaugeMetric("system.disk.io", "By/s", ts, sample.DiskIOBytesPerSec),
						},
					},
				},
			},
		},
	}
	raw, err := proto.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("marshal OTLP ExportMetricsServiceRequest: %w", err)
	}
	return raw, nil
}

func gaugeMetric(name, unit string, ts uint64, val float64) *otlpmetricsv1.Metric {
	return &otlpmetricsv1.Metric{
		Name: name,
		Unit: unit,
		Data: &otlpmetricsv1.Metric_Gauge{
			Gauge: &otlpmetricsv1.Gauge{
				DataPoints: []*otlpmetricsv1.NumberDataPoint{
					{
						TimeUnixNano: ts,
						Value:        &otlpmetricsv1.NumberDataPoint_AsDouble{AsDouble: val},
					},
				},
			},
		},
	}
}

func buildResourceAttributes(p profile.AgentProfile) []*otlpcommonv1.KeyValue {
	attrs := []*otlpcommonv1.KeyValue{
		kv("service.name", p.ServiceName),
		kv("service.version", p.ServiceVersion),
		kv("host.name", p.Hostname),
		kv("os.type", p.OS),
		kv("host.arch", p.Arch),
		kv("deployment.environment.name", p.Env),
	}
	keys := make([]string, 0, len(p.Tags))
	for k := range p.Tags {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		attrs = append(attrs, kv("arimms.tag."+k, p.Tags[k]))
	}
	return attrs
}

func kv(key, val string) *otlpcommonv1.KeyValue {
	return &otlpcommonv1.KeyValue{
		Key:   key,
		Value: &otlpcommonv1.AnyValue{Value: &otlpcommonv1.AnyValue_StringValue{StringValue: val}},
	}
}
