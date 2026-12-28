package nats

import (
	"testing"
	"time"
)

func TestBuildAgentUninstalledEvent(t *testing.T) {
	now := time.Date(2026, 12, 29, 2, 0, 0, 0, time.UTC)
	evt, err := BuildAgentUninstalledEvent(AgentUninstalledPayload{
		AgentID:      "agent-1",
		EnrollmentID: "enr-1",
		NodeID:       "node-1",
	}, now)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if evt.EventID != "uninstall:agent-1:enr-1" || evt.EventType != SubjectAgentUninstalled || evt.Payload.Reason != "AGENT_UNINSTALLED" {
		t.Fatalf("unexpected event: %+v", evt)
	}
}

func TestBuildAgentDiscoveryEventDeterministicID(t *testing.T) {
	t1 := time.Date(2026, 12, 29, 2, 0, 0, 0, time.UTC)
	t2 := t1.Add(5 * time.Minute)
	data := AgentDiscoveryData{
		AgentID:      "agent-1",
		DockerAccess: "accessible",
		DetectedStacks: []DiscoveryStackPayload{
			{Stack: "mongodb", Supported: true, Source: "docker_container", Confidence: "high"},
		},
	}
	e1, err := BuildAgentDiscoveryEvent(data, t1)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	e2, err := BuildAgentDiscoveryEvent(data, t2)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if e1.EventID != e2.EventID || e1.EventType != SubjectAgentDiscoveryUpdated {
		t.Fatalf("expected deterministic EventID: %s vs %s", e1.EventID, e2.EventID)
	}
}
