package nats

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	platformnats "github.com/AR-IMMS/fleet-manager/internal/platform/nats"
	"github.com/google/uuid"
)

type stubLocalRouter struct {
	mu           sync.Mutex
	offline      bool
	pushErr      error
	customErr    error
	restartErr   error
	pushedHashes [][]byte
	invalidated  []string
}

func (s *stubLocalRouter) PushRemoteConfig(_ context.Context, _ domain.AgentID, _ string, cfgHash []byte, _ []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.offline {
		return port.ErrAgentOffline
	}
	if s.pushErr != nil {
		return s.pushErr
	}
	s.pushedHashes = append(s.pushedHashes, cfgHash)
	return nil
}

func (s *stubLocalRouter) SendCustomMessage(_ context.Context, req port.CustomMessageRequest) (port.CustomMessageResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.offline {
		return port.CustomMessageResponse{}, port.ErrAgentOffline
	}
	if s.customErr != nil {
		return port.CustomMessageResponse{}, s.customErr
	}
	return port.CustomMessageResponse{Capability: req.Capability, Type: req.Type, Data: []byte(`{"ok":true}`)}, nil
}

func (s *stubLocalRouter) SendRestartCommand(_ context.Context, _ domain.AgentID) (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.offline {
		return 0, port.ErrAgentOffline
	}
	if s.restartErr != nil {
		return 0, s.restartErr
	}
	return 42, nil
}

func (s *stubLocalRouter) InvalidateEnrollment(_ context.Context, _ domain.AgentID, enrollmentID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.invalidated = append(s.invalidated, enrollmentID)
	return nil
}

type stubHookBinder struct {
	mu        sync.Mutex
	onBound   func(domain.AgentID)
	onUnbound func(domain.AgentID)
	live      map[domain.AgentID]bool
}

func (b *stubHookBinder) SetRouteHooks(onBound, onUnbound func(domain.AgentID)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.onBound = onBound
	b.onUnbound = onUnbound
}

func (b *stubHookBinder) HasLiveSession(agentID domain.AgentID) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.live[agentID]
}

func TestEncodeDecodeConnErrRoundTrip(t *testing.T) {
	sentinels := []error{
		port.ErrAgentOffline,
		port.ErrRemotePushFailed,
		port.ErrCapabilityUnsupported,
		port.ErrCustomMessageTimeout,
		port.ErrCustomMessagePayloadTooLarge,
		port.ErrCustomMessageBusy,
		port.ErrRestartCommandUnsupported,
		port.ErrCommandSendFailed,
	}
	for _, want := range sentinels {
		code, msg := encodeConnErr(want)
		got := decodeConnErr(code, msg)
		if !errors.Is(got, want) {
			t.Fatalf("sentinel %v -> code=%q -> %v mismatch", want, code, got)
		}
	}
}

func TestLiveConnRouter_CrossReplicaRouting_LiveNATS(t *testing.T) {
	url := os.Getenv("FLEET_NATS_URL")
	if url == "" {
		t.Skip("set FLEET_NATS_URL to run live NATS LiveConnRouter test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	clientA, err := platformnats.Connect(ctx, platformnats.Options{URL: url, Name: "replica-a"})
	if err != nil {
		t.Fatalf("Connect replica A: %v", err)
	}
	defer func() { _ = clientA.Close(context.Background()) }()

	clientB, err := platformnats.Connect(ctx, platformnats.Options{URL: url, Name: "replica-b"})
	if err != nil {
		t.Fatalf("Connect replica B: %v", err)
	}
	defer func() { _ = clientB.Close(context.Background()) }()

	agentID, _ := domain.ParseAgentID(uuid.NewString())
	binderB := &stubHookBinder{live: map[domain.AgentID]bool{agentID: true}}
	localA := &stubLocalRouter{offline: true}
	localB := &stubLocalRouter{}

	routerA := NewLiveConnRouter(localA, nil, clientA.Conn(), 3*time.Second, nil)
	defer func() { _ = routerA.Close(context.Background()) }()

	routerB := NewLiveConnRouter(localB, binderB, clientB.Conn(), 3*time.Second, nil)
	defer func() { _ = routerB.Close(context.Background()) }()

	binderB.onBound(agentID)
	_ = clientB.Conn().Flush()

	if err := routerA.PushRemoteConfig(ctx, agentID, "enroll-1", []byte{1, 2, 3}, []byte("yaml")); err != nil {
		t.Fatalf("cross-replica PushRemoteConfig: %v", err)
	}
	prev, err := routerA.SendRestartCommand(ctx, agentID)
	if err != nil || prev != 42 {
		t.Fatalf("cross-replica SendRestartCommand: prev=%d err=%v", prev, err)
	}

	localB.restartErr = port.ErrRestartCommandUnsupported
	if _, err := routerA.SendRestartCommand(ctx, agentID); !errors.Is(err, port.ErrRestartCommandUnsupported) {
		t.Fatalf("expected ErrRestartCommandUnsupported across NATS, got %v", err)
	}

	if err := routerA.InvalidateEnrollment(ctx, agentID, "enroll-1"); err != nil {
		t.Fatalf("InvalidateEnrollment: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		localB.mu.Lock()
		invCount := len(localB.invalidated)
		localB.mu.Unlock()
		if invCount == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	localB.mu.Lock()
	if len(localB.invalidated) != 1 || localB.invalidated[0] != "enroll-1" {
		localB.mu.Unlock()
		t.Fatalf("expected remote InvalidateEnrollment on replica B, got %+v", localB.invalidated)
	}
	localB.mu.Unlock()

	binderB.mu.Lock()
	binderB.live[agentID] = false
	binderB.mu.Unlock()
	binderB.onUnbound(agentID)
	_ = clientB.Conn().Flush()

	if err := routerA.PushRemoteConfig(ctx, agentID, "enroll-1", []byte{4}, []byte("y")); !errors.Is(err, port.ErrAgentOffline) {
		t.Fatalf("expected ErrAgentOffline after unbound, got %v", err)
	}
}

type memRouteDirectory struct {
	mu     sync.Mutex
	routes map[domain.AgentID]string
}

func newMemRouteDirectory() *memRouteDirectory {
	return &memRouteDirectory{routes: make(map[domain.AgentID]string)}
}

func (m *memRouteDirectory) Bind(_ context.Context, agentID domain.AgentID, replicaID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.routes[agentID] = replicaID
	return nil
}

func (m *memRouteDirectory) Unbind(_ context.Context, agentID domain.AgentID, replicaID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	// CAS guard: never remove a route overwritten by another replica.
	if m.routes[agentID] == replicaID {
		delete(m.routes, agentID)
	}
	return nil
}

func (m *memRouteDirectory) Lookup(_ context.Context, agentID domain.AgentID) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	owner, ok := m.routes[agentID]
	return owner, ok, nil
}

func TestShardedLiveConnRouter_BindUnbindCASAndOffline(t *testing.T) {
	routes := newMemRouteDirectory()
	binderA := &stubHookBinder{live: make(map[domain.AgentID]bool)}
	binderB := &stubHookBinder{live: make(map[domain.AgentID]bool)}

	routerA, err := NewShardedLiveConnRouter(&stubLocalRouter{offline: true}, binderA, nil, routes, "rep-a", time.Second, nil)
	if err != nil {
		t.Fatalf("NewShardedLiveConnRouter A: %v", err)
	}
	routerB, err := NewShardedLiveConnRouter(&stubLocalRouter{offline: true}, binderB, nil, routes, "rep-b", time.Second, nil)
	if err != nil {
		t.Fatalf("NewShardedLiveConnRouter B: %v", err)
	}

	// Bind 100 agents on replica A and verify zero per-agent subscriptions created.
	var sampleID domain.AgentID
	for i := 0; i < 100; i++ {
		id, _ := domain.ParseAgentID(uuid.NewString())
		if i == 0 {
			sampleID = id
		}
		binderA.onBound(id)
	}
	if got := routerA.SubscriptionCount(); got != 0 {
		t.Fatalf("expected 0 per-agent subs without NATS conn, got %d", got)
	}
	owner, ok, _ := routes.Lookup(context.Background(), sampleID)
	if !ok || owner != "rep-a" {
		t.Fatalf("expected sampleID bound to rep-a, got owner=%q ok=%v", owner, ok)
	}

	// Fast reconnect: replica B takes over before replica A executes stale unbind.
	binderB.onBound(sampleID)
	binderA.onUnbound(sampleID)
	owner, ok, _ = routes.Lookup(context.Background(), sampleID)
	if !ok || owner != "rep-b" {
		t.Fatalf("stale unbind from rep-a clobbered rep-b route: owner=%q ok=%v", owner, ok)
	}

	// Legitimate unbind by current owner removes route.
	binderB.onUnbound(sampleID)
	if _, ok, _ := routes.Lookup(context.Background(), sampleID); ok {
		t.Fatal("expected route deleted after rep-b unbind")
	}

	// Missing route returns ErrAgentOffline cleanly.
	if err := routerA.PushRemoteConfig(context.Background(), sampleID, "enr-1", []byte{1}, []byte("y")); !errors.Is(err, port.ErrAgentOffline) {
		t.Fatalf("expected ErrAgentOffline, got %v", err)
	}
	_ = routerA.Close(context.Background())
	_ = routerB.Close(context.Background())
}
