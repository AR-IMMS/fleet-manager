// Command fleet-loadsim benchmarks replica-sharded route binding and concurrent
// OpAMP connections for high-scale fleet-manager capacity testing.
package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/session"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	identitynats "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/infrastructure/nats"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

type benchReport struct {
	Mode                        string  `json:"mode"`
	Agents                      int     `json:"agents"`
	Replicas                    int     `json:"replicas"`
	Concurrency                 int     `json:"concurrency"`
	MeasuredSubsWithoutNATS     int     `json:"measured_subs_without_nats"`
	ExpectedShardedSubsPerRep   int     `json:"expected_nats_subs_per_replica_sharded"`
	ExpectedLegacySubsPerRep    int     `json:"expected_nats_subs_per_replica_legacy"`
	BindTotalMS                 float64 `json:"bind_total_ms"`
	BindP95MS                   float64 `json:"bind_p95_ms"`
	LookupTotalMS               float64 `json:"lookup_total_ms"`
	LookupP95MS                 float64 `json:"lookup_p95_ms"`
	DialP95MS                   float64 `json:"dial_p95_ms,omitempty"`
	Connected                   int64   `json:"connected,omitempty"`
	Errors                      int64   `json:"errors"`
	DurationMS                  float64 `json:"duration_ms"`
}

type memRouteDir struct {
	mu     sync.RWMutex
	owners map[domain.AgentID]string
}

func newMemRouteDir(capacity int) *memRouteDir {
	return &memRouteDir{owners: make(map[domain.AgentID]string, capacity)}
}

func (m *memRouteDir) Bind(_ context.Context, id domain.AgentID, replica string) error {
	m.mu.Lock()
	m.owners[id] = replica
	m.mu.Unlock()
	return nil
}

func (m *memRouteDir) Unbind(_ context.Context, id domain.AgentID, replica string) error {
	m.mu.Lock()
	if m.owners[id] == replica {
		delete(m.owners, id)
	}
	m.mu.Unlock()
	return nil
}

func (m *memRouteDir) Lookup(_ context.Context, id domain.AgentID) (string, bool, error) {
	m.mu.RLock()
	owner, ok := m.owners[id]
	m.mu.RUnlock()
	return owner, ok, nil
}

type noopBinder struct {
	onBound   func(domain.AgentID)
	onUnbound func(domain.AgentID)
}

func (b *noopBinder) SetRouteHooks(onBound, onUnbound func(domain.AgentID)) {
	b.onBound = onBound
	b.onUnbound = onUnbound
}

func (b *noopBinder) HasLiveSession(domain.AgentID) bool { return false }

func runLocalBench(agents, replicas, concurrency int) (benchReport, error) {
	if agents <= 0 {
		agents = 100
	}
	if replicas <= 0 {
		replicas = 1
	}
	if concurrency <= 0 {
		concurrency = 16
	}
	startAll := time.Now()
	routes := newMemRouteDir(agents)
	binders := make([]*noopBinder, replicas)
	routers := make([]*identitynats.LiveConnRouter, replicas)
	for r := 0; r < replicas; r++ {
		hub := session.NewRegistry()
		local := session.LocalCommandRouter{Hub: hub}
		binder := &noopBinder{}
		router, err := identitynats.NewShardedLiveConnRouter(
			local,
			binder,
			nil,
			routes,
			fmt.Sprintf("replica-%d", r),
			2*time.Second,
			nil,
		)
		if err != nil {
			return benchReport{}, err
		}
		binders[r] = binder
		routers[r] = router
	}

	ids := make([]domain.AgentID, agents)
	for i := 0; i < agents; i++ {
		id, err := domain.ParseAgentID(uuid.NewString())
		if err != nil {
			return benchReport{}, err
		}
		ids[i] = id
	}

	bindDurations := make([]time.Duration, agents)
	var errCount atomic.Int64
	bindStart := time.Now()
	runParallel(agents, concurrency, func(i int) {
		t0 := time.Now()
		binders[i%replicas].onBound(ids[i])
		bindDurations[i] = time.Since(t0)
	})
	bindTotal := time.Since(bindStart)

	lookupDurations := make([]time.Duration, agents)
	lookupStart := time.Now()
	runParallel(agents, concurrency, func(i int) {
		t0 := time.Now()
		owner, ok, err := routes.Lookup(context.Background(), ids[i])
		lookupDurations[i] = time.Since(t0)
		wantOwner := fmt.Sprintf("replica-%d", i%replicas)
		if err != nil || !ok || owner != wantOwner {
			errCount.Add(1)
		}
	})
	lookupTotal := time.Since(lookupStart)

	measuredSubs := 0
	for _, r := range routers {
		measuredSubs += r.SubscriptionCount()
	}
	for i := 0; i < agents; i++ {
		binders[i%replicas].onUnbound(ids[i])
	}
	for _, r := range routers {
		_ = r.Close(context.Background())
	}

	legacyPerReplica := (agents + replicas - 1) / replicas
	return benchReport{
		Mode:                      "local-bench",
		Agents:                    agents,
		Replicas:                  replicas,
		Concurrency:               concurrency,
		MeasuredSubsWithoutNATS:   measuredSubs,
		ExpectedShardedSubsPerRep: 1,
		ExpectedLegacySubsPerRep:  legacyPerReplica,
		BindTotalMS:               ms(bindTotal),
		BindP95MS:                 percentileMS(bindDurations, 0.95),
		LookupTotalMS:             ms(lookupTotal),
		LookupP95MS:               percentileMS(lookupDurations, 0.95),
		Errors:                    errCount.Load(),
		DurationMS:                ms(time.Since(startAll)),
	}, nil
}

func runOpAMPLoad(ctx context.Context, opampURL string, agents, concurrency int, ramp, duration time.Duration, insecureTLS bool) benchReport {
	startAll := time.Now()
	dialer := websocket.Dialer{
		HandshakeTimeout: 10 * time.Second,
		TLSClientConfig:  &tls.Config{InsecureSkipVerify: insecureTLS}, //nolint:gosec // load-sim opt-in flag
	}
	dials := make([]time.Duration, agents)
	var connected atomic.Int64
	var errCount atomic.Int64
	step := time.Duration(0)
	if agents > 1 && ramp > 0 {
		step = ramp / time.Duration(agents)
	}

	runParallel(agents, concurrency, func(i int) {
		if step > 0 {
			timer := time.NewTimer(step * time.Duration(i))
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
		headers := http.Header{}
		if tok := os.Getenv("FLEET_LOADSIM_TOKEN"); tok != "" {
			headers.Set("Authorization", "Bearer "+tok)
		}
		t0 := time.Now()
		conn, _, err := dialer.DialContext(ctx, opampURL, headers)
		dials[i] = time.Since(t0)
		if err != nil {
			errCount.Add(1)
			return
		}
		defer func() {
			_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(500*time.Millisecond))
			_ = conn.Close()
		}()
		connected.Add(1)

		readDone := make(chan struct{})
		go func() {
			defer close(readDone)
			for {
				if _, _, rErr := conn.ReadMessage(); rErr != nil {
					return
				}
			}
		}()

		deadline := time.NewTimer(duration)
		defer deadline.Stop()
		ping := time.NewTicker(2 * time.Second)
		defer ping.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-deadline.C:
				return
			case <-readDone:
				return
			case <-ping.C:
				if err := conn.WriteControl(websocket.PingMessage, []byte("hb"), time.Now().Add(time.Second)); err != nil {
					errCount.Add(1)
					return
				}
			}
		}
	})

	return benchReport{
		Mode:        "opamp",
		Agents:      agents,
		Concurrency: concurrency,
		Connected:   connected.Load(),
		DialP95MS:   percentileMS(dials, 0.95),
		Errors:      errCount.Load(),
		DurationMS:  ms(time.Since(startAll)),
	}
}

func runParallel(total, workers int, fn func(i int)) {
	if workers <= 0 {
		workers = 1
	}
	ch := make(chan int, total)
	for i := 0; i < total; i++ {
		ch <- i
	}
	close(ch)
	var wg sync.WaitGroup
	for w := 0; w < min(workers, total); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range ch {
				fn(idx)
			}
		}()
	}
	wg.Wait()
}

func ms(d time.Duration) float64 {
	return float64(d.Microseconds()) / 1000.0
}

func percentileMS(samples []time.Duration, p float64) float64 {
	if len(samples) == 0 {
		return 0
	}
	cp := make([]time.Duration, len(samples))
	copy(cp, samples)
	slices.Sort(cp)
	idx := int(float64(len(cp)-1) * p)
	if idx < 0 {
		idx = 0
	}
	if idx >= len(cp) {
		idx = len(cp) - 1
	}
	return ms(cp[idx])
}

func main() {
	mode := flag.String("mode", "local-bench", "simulation mode: local-bench or opamp")
	agents := flag.Int("agents", 500, "number of virtual agents")
	replicas := flag.Int("replicas", 3, "number of simulated fleet-manager replicas (local-bench)")
	concurrency := flag.Int("concurrency", 32, "worker concurrency")
	opampURL := flag.String("opamp-url", "", "target OpAMP WebSocket URL (opamp mode)")
	ramp := flag.Duration("ramp-duration", 2*time.Second, "ramp-up duration (opamp mode)")
	duration := flag.Duration("duration", 5*time.Second, "hold duration per connection (opamp mode)")
	insecureTLS := flag.Bool("insecure-tls", false, "skip TLS verification (opamp mode)")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var report benchReport
	var err error
	switch *mode {
	case "local-bench":
		report, err = runLocalBench(*agents, *replicas, *concurrency)
	case "opamp":
		if *opampURL == "" {
			fmt.Fprintln(os.Stderr, "--opamp-url is required in opamp mode")
			os.Exit(2)
		}
		report = runOpAMPLoad(ctx, *opampURL, *agents, *concurrency, *ramp, *duration, *insecureTLS)
	default:
		fmt.Fprintf(os.Stderr, "unsupported mode %q\n", *mode)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "fleet-loadsim failed: %v\n", err)
		os.Exit(1)
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if encErr := enc.Encode(report); encErr != nil {
		fmt.Fprintf(os.Stderr, "encode report failed: %v\n", encErr)
		os.Exit(1)
	}
	if report.Errors > 0 {
		os.Exit(1)
	}
}
