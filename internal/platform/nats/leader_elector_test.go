package nats

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

type memLeaderKV struct {
	mu      sync.Mutex
	ttl     time.Duration
	now     func() time.Time
	seq     uint64
	entries map[string]memLeaderEntry
}

type memLeaderEntry struct {
	value     []byte
	rev       uint64
	expiresAt time.Time
}

func newMemLeaderKV(ttl time.Duration, now func() time.Time) *memLeaderKV {
	return &memLeaderKV{
		ttl:     ttl,
		now:     now,
		entries: make(map[string]memLeaderEntry),
	}
}

func (m *memLeaderKV) Create(_ context.Context, key string, value []byte) (uint64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	if cur, ok := m.entries[key]; ok && now.Before(cur.expiresAt) {
		return 0, jetstream.ErrKeyExists
	}
	m.seq++
	m.entries[key] = memLeaderEntry{
		value:     append([]byte(nil), value...),
		rev:       m.seq,
		expiresAt: now.Add(m.ttl),
	}
	return m.seq, nil
}

func (m *memLeaderKV) Update(_ context.Context, key string, value []byte, rev uint64) (uint64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	cur, ok := m.entries[key]
	if !ok || !now.Before(cur.expiresAt) || cur.rev != rev {
		return 0, jetstream.ErrKeyNotFound
	}
	m.seq++
	m.entries[key] = memLeaderEntry{
		value:     append([]byte(nil), value...),
		rev:       m.seq,
		expiresAt: now.Add(m.ttl),
	}
	return m.seq, nil
}

func (m *memLeaderKV) Delete(_ context.Context, key string, lastRev uint64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.entries[key]
	if !ok {
		return nil
	}
	if lastRev != 0 && cur.rev != lastRev {
		return jetstream.ErrKeyNotFound
	}
	delete(m.entries, key)
	return nil
}

func TestLeaderElector_MutualExclusionAndFailover(t *testing.T) {
	var mu sync.Mutex
	curTime := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	now := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return curTime
	}
	advance := func(d time.Duration) {
		mu.Lock()
		curTime = curTime.Add(d)
		mu.Unlock()
	}

	kv := newMemLeaderKV(10*time.Second, now)
	e1 := newLeaderElectorWithKV(kv, LeaderElectorOptions{
		Key:           "sweeper",
		ReplicaID:     "replica-1",
		TTL:           10 * time.Second,
		RenewInterval: 20 * time.Millisecond,
	}, nil)
	e2 := newLeaderElectorWithKV(kv, LeaderElectorOptions{
		Key:           "sweeper",
		ReplicaID:     "replica-2",
		TTL:           10 * time.Second,
		RenewInterval: 20 * time.Millisecond,
	}, nil)

	e1.tick(context.Background())
	e2.tick(context.Background())
	if !e1.IsLeader() || e2.IsLeader() {
		t.Fatalf("expected replica-1 leader only, got e1=%t e2=%t", e1.IsLeader(), e2.IsLeader())
	}

	// Renew keeps replica-1 as leader.
	advance(5 * time.Second)
	e1.tick(context.Background())
	e2.tick(context.Background())
	if !e1.IsLeader() || e2.IsLeader() {
		t.Fatalf("expected replica-1 to keep lease on renew, got e1=%t e2=%t", e1.IsLeader(), e2.IsLeader())
	}

	// Graceful stop releases lease so replica-2 takes over immediately.
	if err := e1.Stop(context.Background()); err != nil {
		t.Fatalf("e1.Stop() = %v", err)
	}
	e2.tick(context.Background())
	if e1.IsLeader() || !e2.IsLeader() {
		t.Fatalf("expected failover to replica-2, got e1=%t e2=%t", e1.IsLeader(), e2.IsLeader())
	}

	// Simulate lease loss if key vanishes under replica-2.
	advance(15 * time.Second)
	e2.tick(context.Background())
	if e2.IsLeader() {
		t.Fatal("expected replica-2 to clear IsLeader when Update fails")
	}
}
