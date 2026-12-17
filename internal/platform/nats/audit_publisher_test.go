package nats

import (
	"context"
	"testing"
)

func TestBuildAuditSubjectNormalizesAction(t *testing.T) {
	if got := BuildAuditSubject("fleet.drift.healed"); got != "fleet.audit.fleet_drift_healed" {
		t.Fatalf("BuildAuditSubject = %q", got)
	}
	if got := BuildAuditSubject("  "); got != "fleet.audit.event" {
		t.Fatalf("BuildAuditSubject empty = %q", got)
	}
}

func TestPublishAuditValidation(t *testing.T) {
	var nilClient *Client
	if err := nilClient.PublishAudit(context.Background(), AuditEvent{Action: "fleet.drift.healed", ResourceType: "agent", ResourceID: "a1"}); err == nil {
		t.Fatal("expected uninitialized client error")
	}
}
