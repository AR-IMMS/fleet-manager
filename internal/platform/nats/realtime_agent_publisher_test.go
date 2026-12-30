package nats

import (
	"testing"
	"time"
)

func TestBuildRealtimeAgentEvents(t *testing.T) {
	now := time.Date(2026, 12, 31, 5, 0, 0, 0, time.UTC)

	connEvt, err := BuildAgentConnectivityChangedEvent("agent-1", "enr-1", "online", now, now)
	if err != nil {
		t.Fatalf("unexpected connectivity error: %v", err)
	}
	if connEvt.EventType != SubjectAgentConnectivityChanged || connEvt.Data.Connectivity != "ONLINE" {
		t.Fatalf("unexpected connectivity event: %+v", connEvt)
	}
	if connEvt.Data.LastSeenAt == nil || *connEvt.Data.LastSeenAt != now.Format(time.RFC3339Nano) {
		t.Fatalf("expected last_seen_at to be set, got %+v", connEvt.Data.LastSeenAt)
	}
	if _, err := BuildAgentConnectivityChangedEvent("agent-1", "enr-1", "MAYBE", now, now); err == nil {
		t.Fatal("expected error for invalid connectivity")
	}

	assignEvt, err := BuildAgentAssignmentUpdatedEvent("agent-1", "rev-1", "converged", "policy", "", 3, now)
	if err != nil {
		t.Fatalf("unexpected assignment error: %v", err)
	}
	if assignEvt.EventID != "assign:agent-1:3:CONVERGED" || assignEvt.EventType != SubjectAgentAssignmentUpdated {
		t.Fatalf("unexpected assignment event: %+v", assignEvt)
	}

	invEvt, err := BuildInvitationChangedEvent("inv-1", "node-1", "cancelled", now)
	if err != nil {
		t.Fatalf("unexpected invitation error: %v", err)
	}
	if invEvt.EventID != "inv:inv-1:CANCELLED" || invEvt.Data.NodeID != "node-1" || invEvt.Data.Status != "CANCELLED" {
		t.Fatalf("unexpected invitation event: %+v", invEvt)
	}
	if _, err := BuildInvitationChangedEvent("inv-1", "", "CANCELLED", now); err == nil {
		t.Fatal("expected error when node_id is missing")
	}
}
