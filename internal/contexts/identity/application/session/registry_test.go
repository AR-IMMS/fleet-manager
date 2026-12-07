package session

import (
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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
