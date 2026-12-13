package session

import (
	"context"
	"errors"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"sync"
	"testing"
	"time"
)

type memoryEvidence struct {
	mu       sync.Mutex
	records  map[string]Observation
	versions map[string]uint64
	failures int
}

func (m *memoryEvidence) SaveObservation(_ context.Context, id domain.AgentID, e string, generation uint64, o domain.Observation) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failures > 0 {
		m.failures--
		return false, errors.New("unavailable")
	}
	key := id.String() + e
	if m.versions[key] >= generation {
		return false, nil
	}
	m.records[key] = o
	m.versions[key] = generation
	return true, nil
}
func (m *memoryEvidence) LoadObservation(_ context.Context, id domain.AgentID, e string) (Observation, uint64, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := id.String() + e
	o, ok := m.records[key]
	return o, m.versions[key], ok, nil
}

func TestDurableEvidenceAndExpiry(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	p := principal(t, "e1")
	store := &memoryEvidence{records: map[string]Observation{}, versions: map[string]uint64{}}
	r := NewRegistry()
	r.SetObservationStore(store)
	r.SetObservationFlushInterval(20 * time.Millisecond)
	if err := r.StartObservationPersistence(1, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), time.Second)
		defer stopCancel()
		if err := r.StopObservationPersistence(stopCtx); err != nil {
			t.Errorf("stop persistence: %v", err)
		}
	})
	closed := 0
	l := r.Open(p, func() { closed++ })
	if !r.Accept(l, now) {
		t.Fatal("admission")
	}
	healthy := true
	if ok, _ := r.Observe(l, Report{Sequence: 1, Capabilities: ReportsHeartbeat, Healthy: &healthy, Description: &Description{Hostname: "worker"}}, now); !ok {
		t.Fatal("observe")
	}
	waitFor(t, func() bool {
		store.mu.Lock()
		defer store.mu.Unlock()
		return len(store.records) == 1
	})
	restarted := NewRegistry()
	restarted.SetObservationStore(store)
	old, err := restarted.ReadEvidence(ctx, p.AgentID(), "e1", now.Add(time.Second))
	if err != nil || old.Live || old.Connectivity.Status != Unknown || old.Observation.Description.Hostname != "worker" {
		t.Fatalf("restored evidence: %+v %v", old, err)
	}
	next, err := restarted.ReadEvidence(ctx, p.AgentID(), "e2", now)
	if err != nil || !next.Observation.ReceivedAt.IsZero() {
		t.Fatal("generation leak")
	}
	r.Expire(now.Add(LivenessBudget))
	if closed != 1 || r.Get(p.AgentID(), "e1", now.Add(LivenessBudget), LivenessBudget).Status != Offline {
		t.Fatal("silent heartbeat connection not expired")
	}
	l = r.Open(p, func() { closed++ })
	if !r.Accept(l, now) {
		t.Fatal("reconnect")
	}
	if ok, _ := r.Observe(l, Report{Sequence: 1}, now); !ok {
		t.Fatal("observe")
	}
	r.Expire(now.Add(LivenessBudget))
	if closed != 1 {
		t.Fatal("non-heartbeat peer closed")
	}
	e, err := r.ReadEvidence(ctx, p.AgentID(), "e1", now.Add(LivenessBudget))
	if err != nil || e.Connectivity.Status != Unknown {
		t.Fatal("non-heartbeat silence falsely online")
	}
	store.mu.Lock()
	store.failures = 1
	store.mu.Unlock()
	if ok, _ := r.Observe(l, Report{Sequence: 2, Description: &Description{Hostname: "not durable"}}, now); !ok {
		t.Fatal("asynchronous write failure changed acceptance")
	}
	o, _ := r.GetObservation(p.AgentID(), "e1")
	if o.Description.Hostname != "not durable" {
		t.Fatal("accepted in-memory observation missing")
	}
	waitFor(t, func() bool {
		store.mu.Lock()
		defer store.mu.Unlock()
		return store.records[p.AgentID().String()+"e1"].Sequence == 2
	})
	store.mu.Lock()
	if generation := store.versions[p.AgentID().String()+"e1"]; generation != 3 {
		store.mu.Unlock()
		t.Fatalf("database generation did not advance monotonically: %d", generation)
	}
	store.mu.Unlock()
}
