package session

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

func principal(t *testing.T, enrollment string) domain.Principal {
	t.Helper()
	p, err := domain.NewPrincipal("bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5", enrollment, "credential")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestOwnershipAndGeneration(t *testing.T) {
	r := NewRegistry()
	p := principal(t, "e1")
	now := time.Now()
	closes := 0
	a := r.Open(p, func() { closes++ })
	b := r.Open(p, func() { closes++ })
	if r.Get(p.AgentID(), "e1", now, time.Minute).Status != Unknown {
		t.Fatal("pending socket became online")
	}
	if !r.Accept(a, now) || !r.Accept(b, now.Add(time.Second)) || closes != 1 {
		t.Fatal("replacement failed")
	}
	if r.Accept(a, now.Add(2*time.Second)) {
		t.Fatal("stale message accepted")
	}
	r.Close(a, now)
	if r.Get(p.AgentID(), "e1", now.Add(time.Second), time.Minute).Status != Online {
		t.Fatal("late close ended new owner")
	}
	if r.Get(p.AgentID(), "e1", now.Add(2*time.Minute), time.Minute).Status != Unknown {
		t.Fatal("silent session falsely online")
	}
	r.InvalidateEnrollment(p.AgentID(), "e1")
	if closes != 2 || r.Accept(b, now) || r.Get(p.AgentID(), "e1", now, time.Minute).Status != Offline {
		t.Fatal("revoke failed")
	}
	c := r.Open(principal(t, "e2"), func() { closes++ })
	if !r.Accept(c, now) {
		t.Fatal("new enrollment denied")
	}
	r.InvalidateEnrollment(p.AgentID(), "e1")
	if closes != 2 || r.Get(p.AgentID(), "e2", now, time.Minute).Status != Online {
		t.Fatal("old revoke affected new enrollment")
	}
}

func TestPendingRevocationAndDelayedFirstReport(t *testing.T) {
	r := NewRegistry()
	p := principal(t, "e1")
	now := time.Now()
	closes := 0
	a := r.Open(p, func() { closes++ })
	b := r.Open(p, func() { closes++ })
	if !r.Accept(b, now) || r.Accept(a, now) {
		t.Fatal("old pending lease stole ownership")
	}
	r.InvalidateEnrollment(p.AgentID(), "e1")
	if closes != 2 || r.Accept(a, now) || r.Accept(b, now) {
		t.Fatal("revoked pending lease resurrected")
	}
}

// Concurrent messages and close callbacks must not restore a fenced owner.
func TestConcurrentReplacementAndLateClose(t *testing.T) {
	r := NewRegistry()
	p := principal(t, "e1")
	now := time.Now()
	var closes atomic.Int64
	a := r.Open(p, func() { closes.Add(1) })
	b := r.Open(p, func() { closes.Add(1) })
	var wg sync.WaitGroup
	for _, l := range []*Lease{a, b} {
		wg.Add(1)
		go func(l *Lease) { defer wg.Done(); r.Accept(l, now) }(l)
	}
	wg.Wait()
	r.Close(a, now)
	if r.Accept(a, now) || !r.Accept(b, now) || closes.Load() != 1 || r.Get(p.AgentID(), "e1", now, time.Minute).Status != Online {
		t.Fatal("concurrent replacement did not fence old owner")
	}
}

type spyConnectedObserver struct {
	mu     sync.Mutex
	events []port.AgentConnectedEvent
}

func (s *spyConnectedObserver) OnAgentConnected(_ context.Context, ev port.AgentConnectedEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, ev)
}

func TestAgentConnectedObserverFiresOnAcceptAndComponentsComplete(t *testing.T) {
	r := NewRegistry()
	spy := &spyConnectedObserver{}
	r.SetAgentConnectedObserver(spy)

	p := principal(t, "e1")
	now := time.Now().UTC()
	l := r.Open(p, func() {})
	if !r.Accept(l, now) || !r.Accept(l, now.Add(time.Second)) {
		t.Fatal("expected accept to succeed")
	}
	if len(spy.events) != 1 || spy.events[0].ComponentsComplete {
		t.Fatalf("expected 1 connect event with ComponentsComplete=false, got %+v", spy.events)
	}

	// Message 1 without complete components does not re-notify.
	res1 := r.ObserveReportContext(context.Background(), l, Report{
		Sequence:     1,
		Capabilities: ReportsAvailableComponents,
		Components:   &domain.ComponentInventory{Hash: "h1", Complete: false},
	}, now.Add(2*time.Second))
	if !res1.Accepted || len(spy.events) != 1 {
		t.Fatalf("unexpected res1=%+v events=%+v", res1, spy.events)
	}

	// Message 2 with complete components fires ComponentsComplete=true once.
	res2 := r.ObserveReportContext(context.Background(), l, Report{
		Sequence:     2,
		Capabilities: ReportsAvailableComponents,
		Components: &domain.ComponentInventory{
			Hash:     "h1",
			Complete: true,
			Items:    []domain.ComponentRef{{Kind: "receiver", Type: "nop"}},
		},
	}, now.Add(3*time.Second))
	if !res2.Accepted || len(spy.events) != 2 || !spy.events[1].ComponentsComplete {
		t.Fatalf("expected second connect event with ComponentsComplete=true, got %+v", spy.events)
	}

	// Duplicate/subsequent report does not emit another event on same lease.
	_ = r.ObserveReportContext(context.Background(), l, Report{
		Sequence:     3,
		Capabilities: ReportsAvailableComponents,
	}, now.Add(4*time.Second))
	if len(spy.events) != 2 {
		t.Fatalf("expected no extra connect events, got %d", len(spy.events))
	}
}
