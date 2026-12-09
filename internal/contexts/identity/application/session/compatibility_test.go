package session

import (
	"context"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

func TestRuntimeComponentNegotiation(t *testing.T) {
	r := NewRegistry()
	p := principal(t, "e1")
	now := time.Now().UTC()
	l := r.Open(p, func() {})
	if !r.Accept(l, now) {
		t.Fatal("admit")
	}
	redis := domain.ComponentRef{Kind: "receiver", Type: "redis"}
	required := []domain.ComponentRef{redis}
	caps := ReportsAvailableComponents | AcceptsRemoteConfig | ReportsHeartbeat
	send := func(seq uint64, components *domain.ComponentInventory, desc *Description, capabilities uint64) ObserveResult {
		return r.ObserveReportContext(context.Background(), l, Report{Sequence: seq, Components: components, Description: desc, Capabilities: capabilities}, now)
	}
	eligible := func() bool { return r.CheckCompatibility(p.AgentID(), "e1", required, now).Compatible }
	desc := &Description{ServiceName: "ar-imms-otelcol", ServiceVersion: "0.1.0", OS: "linux"}
	result := send(1, &domain.ComponentInventory{Hash: "01"}, desc, caps)
	if !result.Accepted || !result.RequestFullState || !result.RequestAvailableComponents || eligible() {
		t.Fatalf("hash-only accepted: %+v", result)
	}
	full := &domain.ComponentInventory{Hash: "01", Complete: true, Items: required}
	result = send(2, full, nil, caps)
	if !result.Accepted || result.RequestAvailableComponents || !eligible() {
		t.Fatalf("full report rejected: %+v", result)
	}
	// Callers cannot mutate an accepted inventory by retaining input/output slices.
	full.Items[0].Type = "tampered"
	obs, _ := r.GetObservation(p.AgentID(), "e1")
	obs.Components.Items[0].Type = "tampered"
	required = []domain.ComponentRef{redis}
	if !eligible() {
		t.Fatal("inventory mutated through caller-owned slice")
	}
	result = send(3, &domain.ComponentInventory{Hash: "01"}, nil, 0)
	if result.RequestAvailableComponents || !eligible() {
		t.Fatal("same hash lost inventory")
	}
	result = send(4, &domain.ComponentInventory{Hash: "02"}, nil, 0)
	if !result.RequestAvailableComponents || eligible() {
		t.Fatal("new hash reused old inventory")
	}
	result = send(5, &domain.ComponentInventory{Hash: "02", Complete: true, Items: required}, nil, caps)
	if result.RequestAvailableComponents || !eligible() {
		t.Fatal("new full report not accepted")
	}
	// Gap cannot retain a compressed inventory or description.
	result = send(7, &domain.ComponentInventory{Hash: "02"}, nil, caps)
	if !result.RequestFullState || !result.RequestAvailableComponents || eligible() {
		t.Fatal("gap reused old inventory")
	}
	send(8, &domain.ComponentInventory{Hash: "02", Complete: true, Items: required}, desc, caps)
	if !eligible() {
		t.Fatal("full state not restored")
	}
	if r.CheckCompatibility(p.AgentID(), "e1", required, now.Add(LivenessBudget)).Compatible {
		t.Fatal("stale observation authorized")
	}
	other := r.Open(p, func() {})
	if !r.Accept(other, now) {
		t.Fatal("reconnect")
	}
	if eligible() {
		t.Fatal("new session inherited prior evidence")
	}
}
