package metrics

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/cmd/fleet-sim/internal/profile"
	otlpcollectormetricsv1 "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	"google.golang.org/protobuf/proto"
)

func TestSyntheticSourceBoundsDeterminismAndSpike(t *testing.T) {
	s1 := NewSyntheticSource(42, "2")
	s2 := NewSyntheticSource(42, "2")
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	for step := range 5 {
		ts := now.Add(time.Duration(step) * 15 * time.Second)
		a, okA := s1.Sample("sim-node-001", ts)
		b, okB := s2.Sample("sim-node-001", ts)
		if !okA || !okB {
			t.Fatal("expected valid sample")
		}
		if a != b {
			t.Fatalf("non-deterministic sample at step %d: %+v != %+v", step, a, b)
		}
		if a.CPUUtilization < 0 || a.CPUUtilization > 1 || a.MemoryUtilization < 0 || a.MemoryUtilization > 1 {
			t.Fatalf("out-of-bounds utilization: %+v", a)
		}
		if a.DiskIOBytesPerSec < 0 {
			t.Fatalf("negative disk IO: %+v", a)
		}
	}

	spike, ok := s1.Sample("sim-node-002", now)
	if !ok || spike.CPUUtilization != 0.96 {
		t.Fatalf("expected spike CPU 0.96 for sim-node-002, got %+v", spike)
	}
}

func TestParseHostMetricsConfig(t *testing.T) {
	t.Run("host_metrics with custom interval", func(t *testing.T) {
		raw := []byte("receivers:\n  host_metrics:\n    collection_interval: 5s\nservice:\n  pipelines:\n    metrics:\n      receivers: [host_metrics]\n")
		d := ParseHostMetricsConfig(raw)
		if !d.Enabled || d.CollectionInterval != 5*time.Second {
			t.Fatalf("got %+v, want enabled with 5s", d)
		}
	})

	t.Run("hostmetrics alias with default interval", func(t *testing.T) {
		raw := []byte("receivers:\n  hostmetrics/sim:\n    scrapers: {}\nservice:\n  pipelines:\n    metrics/host:\n      receivers: [hostmetrics/sim]\n")
		d := ParseHostMetricsConfig(raw)
		if !d.Enabled || d.CollectionInterval != defaultCollectionInterval {
			t.Fatalf("got %+v, want enabled with default 15s", d)
		}
	})

	t.Run("disabled when pipeline lacks hostmetrics", func(t *testing.T) {
		raw := []byte("receivers:\n  nop:\nservice:\n  pipelines:\n    metrics:\n      receivers: [nop]\n")
		d := ParseHostMetricsConfig(raw)
		if d.Enabled {
			t.Fatalf("expected disabled directive, got %+v", d)
		}
	})
}

func TestOTLPEmitterExportsProtobufAndHaltsOnUnauthorized(t *testing.T) {
	var status atomic.Int32
	status.Store(http.StatusOK)

	var mu sync.Mutex
	var gotRequests []*otlpcollectormetricsv1.ExportMetricsServiceRequest
	var gotContentType string
	var gotAuth string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotContentType = r.Header.Get("Content-Type")
		gotAuth = r.Header.Get("Authorization")
		mu.Unlock()

		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if code := int(status.Load()); code != http.StatusOK {
			w.WriteHeader(code)
			return
		}
		var req otlpcollectormetricsv1.ExportMetricsServiceRequest
		if err := proto.Unmarshal(body, &req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		gotRequests = append(gotRequests, &req)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	em := NewOTLPEmitter(EmitterConfig{
		Endpoint:   srv.URL,
		Token:      "otlp-write-secret",
		Profile:    profile.Generate(0, profile.PresetLinuxOnly, nil),
		Source:     NewSyntheticSource(7, ""),
		HTTPClient: srv.Client(),
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})

	em.ApplyRemoteConfig([]byte("receivers:\n  host_metrics:\n    collection_interval: 25ms\nservice:\n  pipelines:\n    metrics:\n      receivers: [host_metrics]\n"))
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && em.EmittedCount() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if em.EmittedCount() == 0 {
		t.Fatal("expected at least 1 emitted OTLP batch")
	}

	mu.Lock()
	if gotContentType != "application/x-protobuf" || gotAuth != "Bearer otlp-write-secret" {
		mu.Unlock()
		t.Fatalf("content-type=%q auth=%q", gotContentType, gotAuth)
	}
	first := gotRequests[0]
	mu.Unlock()

	metrics := first.GetResourceMetrics()[0].GetScopeMetrics()[0].GetMetrics()
	if len(metrics) != 3 || metrics[0].GetName() != "system.cpu.utilization" {
		t.Fatalf("unexpected metrics payload: %+v", metrics)
	}

	// Simulate token revocation -> 401 halts emitter immediately.
	status.Store(http.StatusUnauthorized)
	if err := em.EmitOnce(context.Background(), time.Now()); err == nil {
		t.Fatal("expected error on 401")
	}
	if !em.IsRevoked() {
		t.Fatal("expected emitter to mark revoked after 401")
	}
	em.Stop()
}
