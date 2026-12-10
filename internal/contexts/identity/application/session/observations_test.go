package session

import (
	"testing"
	"time"
)

func TestObservationPartialMergeAndSequenceFence(t *testing.T) {
	r := NewRegistry()
	p := principal(t, "e1")
	now := time.Now()
	a := r.Open(p, func() {})
	if !r.Accept(a, now) {
		t.Fatal("accept")
	}
	healthy := true
	ok, full := r.Observe(a, Report{Sequence: 10, Description: &Description{Hostname: "worker"}, Healthy: &healthy, Capabilities: 1}, now)
	if !ok || !full {
		t.Fatal("new owner must request full state")
	}
	later := now.Add(time.Second)
	if ok, full = r.Observe(a, Report{Sequence: 11, Capabilities: 1}, later); !ok || full {
		t.Fatal("normal partial report")
	}
	got, _ := r.GetObservation(p.AgentID(), "e1")
	if got.Health != "HEALTHY" || !got.HealthAt.Equal(now) || got.Description.Hostname != "worker" || !got.ReceivedAt.Equal(later) {
		t.Fatal("partial report overwrote facts or refreshed health")
	}
	healthy = false
	r.Observe(a, Report{Sequence: 10, Healthy: &healthy}, later.Add(time.Second))
	got, _ = r.GetObservation(p.AgentID(), "e1")
	if got.Health != "HEALTHY" || !got.ReceivedAt.Equal(later) {
		t.Fatal("old report overwrote state")
	}
	if ok, full = r.Observe(a, Report{Sequence: 13, Capabilities: 1}, later.Add(time.Second)); !ok || !full {
		t.Fatal("gap did not request full state")
	}
	got, _ = r.GetObservation(p.AgentID(), "e1")
	if got.Health != "" || !got.DescriptionAt.IsZero() {
		t.Fatal("gap retained uncertain fields")
	}
	b := r.Open(p, func() {})
	if !r.Accept(b, later) {
		t.Fatal("new owner denied")
	}
	if ok, _ = r.Observe(a, Report{Sequence: 14, Healthy: &healthy}, later); ok {
		t.Fatal("superseded owner published")
	}
	if _, ok = r.GetObservation(p.AgentID(), "e1"); ok {
		t.Fatal("new session inherited old observations")
	}
	r.Observe(b, Report{Sequence: 1, Healthy: &healthy}, later)
	if _, ok = r.GetObservation(p.AgentID(), "e2"); ok {
		t.Fatal("generation boundary leaked")
	}
	r.InvalidateEnrollment(p.AgentID(), "e1")
	if ok, _ = r.Observe(b, Report{Sequence: 2, Healthy: &healthy}, later); ok {
		t.Fatal("revoked owner published")
	}
}
