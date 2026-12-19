package nats

import (
	"context"
	"testing"
	"time"
)

func TestBuildAndValidateAgentHardwareEvent(t *testing.T) {
	now := time.Date(2026, 12, 19, 9, 12, 34, 0, time.UTC)
	evt1, err := BuildAgentHardwareEvent(AgentHardwareData{
		AgentID:      "53f483f1-41e8-478f-97b5-2a408dddeaa7",
		SerialNumber: "PF3A9K21",
		CPUArch:      "amd64",
		PrimaryIP:    "192.168.1.45",
		IPAddresses:  []string{"192.168.1.45"},
		OS:           "windows",
		OSVersion:    "Windows 11 Pro 23H2",
		Vendor:       "LENOVO",
		Hostname:     "DESKTOP-WIN11",
	}, now)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if evt1.EventType != SubjectAgentHardwareUpdated || evt1.SchemaVersion != 1 {
		t.Fatalf("unexpected event header: %+v", evt1)
	}
	evt2, err := BuildAgentHardwareEvent(evt1.Data, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if evt1.EventID != evt2.EventID {
		t.Fatalf("expected deterministic event_id for identical hardware, got %q vs %q", evt1.EventID, evt2.EventID)
	}

	var nilClient *Client
	if err := nilClient.PublishAgentHardware(context.Background(), evt1); err == nil {
		t.Fatal("expected error for nil client")
	}
}
