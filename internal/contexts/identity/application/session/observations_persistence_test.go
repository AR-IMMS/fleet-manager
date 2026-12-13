package session

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

type storedObservation struct {
	observation Observation
	generation  uint64
}

type controlledObservationStore struct {
	mu              sync.Mutex
	records         map[string]storedObservation
	saves           int
	failures        int
	blockFirst      bool
	firstStarted    chan struct{}
	releaseFirst    chan struct{}
	releaseOnce     sync.Once
	blockLoad       bool
	loadStarted     chan struct{}
	releaseLoad     chan struct{}
	loadOnce        sync.Once
	loadReleaseOnce sync.Once
}

func (s *controlledObservationStore) unblockFirstSave() {
	s.releaseOnce.Do(func() { close(s.releaseFirst) })
}

func (s *controlledObservationStore) blockNextLoad() {
	s.mu.Lock()
	s.blockLoad = true
	s.mu.Unlock()
}

func (s *controlledObservationStore) unblockLoad() {
	s.loadReleaseOnce.Do(func() { close(s.releaseLoad) })
}

func newControlledObservationStore() *controlledObservationStore {
	return &controlledObservationStore{
		records:      make(map[string]storedObservation),
		firstStarted: make(chan struct{}),
		releaseFirst: make(chan struct{}),
		loadStarted:  make(chan struct{}),
		releaseLoad:  make(chan struct{}),
	}
}

func observationRecordKey(id domain.AgentID, enrollment string) string {
	return id.String() + "/" + enrollment
}

func (s *controlledObservationStore) SaveObservation(_ context.Context, id domain.AgentID, enrollment string, generation uint64, observation domain.Observation) (bool, error) {
	s.mu.Lock()
	s.saves++
	saveNumber := s.saves
	if saveNumber == 1 && s.blockFirst {
		close(s.firstStarted)
		s.mu.Unlock()
		<-s.releaseFirst
		s.mu.Lock()
	}
	if s.failures > 0 {
		s.failures--
		s.mu.Unlock()
		return false, errors.New("temporary store failure")
	}
	key := observationRecordKey(id, enrollment)
	if current, ok := s.records[key]; ok && current.generation >= generation {
		s.mu.Unlock()
		return false, nil
	}
	s.records[key] = storedObservation{observation: observation, generation: generation}
	s.mu.Unlock()
	return true, nil
}

func (s *controlledObservationStore) LoadObservation(_ context.Context, id domain.AgentID, enrollment string) (domain.Observation, uint64, bool, error) {
	s.mu.Lock()
	value, ok := s.records[observationRecordKey(id, enrollment)]
	block := s.blockLoad
	s.blockLoad = false
	s.mu.Unlock()
	if block {
		s.loadOnce.Do(func() { close(s.loadStarted) })
		<-s.releaseLoad
	}
	return value.observation, value.generation, ok, nil
}

func (s *controlledObservationStore) saved(id domain.AgentID, enrollment string) (storedObservation, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok := s.records[observationRecordKey(id, enrollment)]
	return value, ok
}

func (s *controlledObservationStore) saveCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saves
}

func startPersistenceForTest(t *testing.T, r *Registry, store *controlledObservationStore, workers int) {
	t.Helper()
	r.SetObservationStore(store)
	r.SetObservationFlushInterval(20 * time.Millisecond)
	if err := r.StartObservationPersistence(workers, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := r.StopObservationPersistence(ctx); err != nil {
			t.Errorf("stop observation persistence: %v", err)
		}
	})
}

func observeLease(t *testing.T, r *Registry, l *Lease, sequence uint64, hostname string, now time.Time) {
	t.Helper()
	if accepted, _ := r.Observe(l, Report{Sequence: sequence, Description: &Description{Hostname: hostname}}, now); !accepted {
		t.Fatalf("observation %d was rejected", sequence)
	}
}

func waitFor(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		if condition() {
			return
		}
		select {
		case <-deadline:
			t.Fatal("timed out waiting for asynchronous persistence")
		case <-ticker.C:
		}
	}
}

func TestObservationPersistenceCoalescesLatestAndRetries(t *testing.T) {
	store := newControlledObservationStore()
	store.blockFirst = true
	defer store.unblockFirstSave()
	store.failures = 1
	r := NewRegistry()
	startPersistenceForTest(t, r, store, 1)
	p := principal(t, "e1")
	now := time.Now().UTC()
	l := r.Open(p, func() {})
	if !r.Accept(l, now) {
		t.Fatal("accept")
	}

	observeLease(t, r, l, 1, "first", now)
	select {
	case <-store.firstStarted:
	case <-time.After(time.Second):
		t.Fatal("worker did not start persistence")
	}

	// Updates for this enrollment must coalesce while Mongo is slow.
	observeLease(t, r, l, 2, "intermediate", now.Add(time.Second))
	observeLease(t, r, l, 3, "latest", now.Add(2*time.Second))
	store.unblockFirstSave()

	waitFor(t, func() bool {
		value, ok := store.saved(p.AgentID(), "e1")
		return ok && value.observation.Description.Hostname == "latest" && value.observation.Sequence == 3 && value.generation == 3
	})
	if count := store.saveCount(); count > 4 {
		t.Fatalf("coalescing caused too many writes: %d", count)
	}
}

func TestObservationPersistenceLoadsGenerationAfterRestart(t *testing.T) {
	store := newControlledObservationStore()
	first := NewRegistry()
	startPersistenceForTest(t, first, store, 1)
	p := principal(t, "e1")
	now := time.Now().UTC()
	l := first.Open(p, func() {})
	if !first.Accept(l, now) {
		t.Fatal("first accept")
	}
	observeLease(t, first, l, 1, "before-restart", now)
	waitFor(t, func() bool {
		value, ok := store.saved(p.AgentID(), "e1")
		return ok && value.generation > 0
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := first.StopObservationPersistence(ctx); err != nil {
		t.Fatal(err)
	}

	second := NewRegistry()
	startPersistenceForTest(t, second, store, 1)
	l = second.Open(p, func() {})
	if !second.Accept(l, now.Add(time.Second)) {
		t.Fatal("second accept")
	}
	observeLease(t, second, l, 1, "after-restart", now.Add(time.Second))
	waitFor(t, func() bool {
		value, ok := store.saved(p.AgentID(), "e1")
		return ok && value.observation.Description.Hostname == "after-restart" && value.generation > 1
	})
}

func TestReadEvidencePrefersReportAcceptedDuringMongoRead(t *testing.T) {
	store := newControlledObservationStore()
	r := NewRegistry()
	startPersistenceForTest(t, r, store, 1)
	p := principal(t, "e1")
	now := time.Now().UTC()
	first := r.Open(p, func() {})
	if !r.Accept(first, now) {
		t.Fatal("first accept")
	}
	observeLease(t, r, first, 1, "persisted-old", now)
	waitFor(t, func() bool {
		value, ok := store.saved(p.AgentID(), "e1")
		return ok && value.observation.Description.Hostname == "persisted-old"
	})

	second := r.Open(p, func() {})
	if !r.Accept(second, now.Add(time.Second)) {
		t.Fatal("second accept")
	}
	store.blockNextLoad()
	evidenceResult := make(chan Evidence, 1)
	evidenceError := make(chan error, 1)
	go func() {
		evidence, err := r.ReadEvidence(context.Background(), p.AgentID(), "e1", now.Add(2*time.Second))
		evidenceResult <- evidence
		evidenceError <- err
	}()
	select {
	case <-store.loadStarted:
	case <-time.After(time.Second):
		t.Fatal("ReadEvidence did not query Mongo")
	}

	observeLease(t, r, second, 1, "fresh-in-ram", now.Add(2*time.Second))
	store.unblockLoad()
	evidence := <-evidenceResult
	if err := <-evidenceError; err != nil {
		t.Fatal(err)
	}
	if evidence.Observation.Description.Hostname != "fresh-in-ram" || !evidence.Live {
		t.Fatalf("stale Mongo evidence beat a report accepted in RAM: %+v", evidence)
	}
}

func TestObservationPersistenceForOtherAgentDoesNotWaitOnMongo(t *testing.T) {
	store := newControlledObservationStore()
	store.blockFirst = true
	defer store.unblockFirstSave()
	r := NewRegistry()
	startPersistenceForTest(t, r, store, 2)
	now := time.Now().UTC()
	firstPrincipal := principal(t, "e1")
	first := r.Open(firstPrincipal, func() {})
	if !r.Accept(first, now) {
		t.Fatal("first accept")
	}
	observeLease(t, r, first, 1, "blocked", now)
	select {
	case <-store.firstStarted:
	case <-time.After(time.Second):
		t.Fatal("worker did not start persistence")
	}

	otherPrincipal, err := domain.NewPrincipal("c7c021b9-12bd-43ad-a3c8-60c92103fdc0", "e2", "credential")
	if err != nil {
		t.Fatal(err)
	}
	other := r.Open(otherPrincipal, func() {})
	if !r.Accept(other, now) {
		t.Fatal("second agent accept")
	}
	done := make(chan bool, 1)
	go func() {
		accepted, _ := r.Observe(other, Report{Sequence: 1, Description: &Description{Hostname: "independent"}}, now)
		done <- accepted
	}()
	select {
	case accepted := <-done:
		if !accepted {
			t.Fatal("observation for other agent was rejected")
		}
	case <-time.After(250 * time.Millisecond):
		store.unblockFirstSave()
		t.Fatal("observation for another agent waited on Mongo")
	}
	store.unblockFirstSave()
}

func TestObservationPersistenceScalesBeyond1024WithoutDrops(t *testing.T) {
	store := newControlledObservationStore()
	store.blockFirst = true
	defer store.unblockFirstSave()
	r := NewRegistry()
	startPersistenceForTest(t, r, store, 1)
	now := time.Now().UTC()
	const totalAgents = 1200
	for i := 0; i < totalAgents; i++ {
		id := fmt.Sprintf("bfbfe8c8-%04x-4b77-86b0-29071c9ca1e5", i)
		p, err := domain.NewPrincipal(id, "e1", "credential")
		if err != nil {
			t.Fatal(err)
		}
		l := r.Open(p, func() {})
		if l == nil || !r.Accept(l, now) {
			t.Fatalf("admission failed for agent %d", i)
		}
		accepted, _ := r.Observe(l, Report{Sequence: 1}, now)
		if !accepted {
			t.Fatalf("observation %d was rejected unexpectedly", i)
		}
		r.Close(l, now)
	}
	store.unblockFirstSave()
	waitFor(t, func() bool {
		store.mu.Lock()
		defer store.mu.Unlock()
		return len(store.records) == totalAgents
	})
}
