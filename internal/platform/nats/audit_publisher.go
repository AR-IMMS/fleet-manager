package nats

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"
)

// AuditEvent is the centralized NATS JetStream audit fact emitted by Fleet Manager.
type AuditEvent struct {
	EventID      string            `json:"event_id"`
	EventType    string            `json:"event_type"`
	OccurredAt   time.Time         `json:"occurred_at"`
	Producer     string            `json:"producer"`
	ActorID      string            `json:"actor_id"`
	ActorType    string            `json:"actor_type"`
	Action       string            `json:"action"`
	ResourceType string            `json:"resource_type"`
	ResourceID   string            `json:"resource_id"`
	Outcome      string            `json:"outcome"`
	Details      map[string]string `json:"details,omitempty"`
}

// BuildAuditSubject maps a Fleet audit action to a single-token NATS subject suffix.
func BuildAuditSubject(action string) string {
	token := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			return r
		}
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return '_'
	}, strings.TrimSpace(action))
	if token == "" {
		token = "event"
	}
	return SubjectAuditEventPrefix + token
}

// PublishAudit publishes an idempotent centralized audit event to FLEET_EVENTS (fleet.audit.<action>).
func (c *Client) PublishAudit(ctx context.Context, evt AuditEvent) error {
	if ctx == nil || c == nil || c.js == nil {
		return errors.New("NATS audit publisher is not initialized")
	}
	if strings.TrimSpace(evt.Action) == "" || strings.TrimSpace(evt.ResourceType) == "" || strings.TrimSpace(evt.ResourceID) == "" {
		return errors.New("audit action, resource_type, and resource_id are required")
	}
	if strings.TrimSpace(evt.EventID) == "" {
		evt.EventID = uuid.NewString()
	}
	if strings.TrimSpace(evt.EventType) == "" {
		evt.EventType = "audit.fact"
	}
	if evt.OccurredAt.IsZero() {
		evt.OccurredAt = time.Now().UTC()
	} else {
		evt.OccurredAt = evt.OccurredAt.UTC()
	}
	if strings.TrimSpace(evt.Producer) == "" {
		evt.Producer = "agent-management"
	}
	if strings.TrimSpace(evt.ActorType) == "" {
		evt.ActorType = "system"
	}
	if strings.TrimSpace(evt.ActorID) == "" {
		evt.ActorID = "fleet-manager"
	}
	if strings.TrimSpace(evt.Outcome) == "" {
		evt.Outcome = "success"
	}
	payload, err := json.Marshal(evt)
	if err != nil {
		return fmt.Errorf("marshal fleet audit event: %w", err)
	}
	subject := BuildAuditSubject(evt.Action)
	if _, err := c.js.Publish(ctx, subject, payload, jetstream.WithMsgID(evt.EventID)); err != nil {
		return fmt.Errorf("publish %s: %w", subject, err)
	}
	return nil
}
