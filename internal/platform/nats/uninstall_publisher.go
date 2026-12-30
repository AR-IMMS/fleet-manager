package nats

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// AgentUninstalledPayload describes an agent-initiated uninstall fact published
// by Fleet Manager to Core Backend and OTLP Ingress.
type AgentUninstalledPayload struct {
	AgentID      string `json:"agent_id"`
	EnrollmentID string `json:"enrollment_id"`
	NodeID       string `json:"node_id"`
	Reason       string `json:"reason"`
	AgentVersion string `json:"agent_version,omitempty"`
	Purge        bool   `json:"purge,omitempty"`
}

// AgentUninstalledEvent is the JetStream envelope published on fleet.agent.uninstalled.
type AgentUninstalledEvent struct {
	EventID       string                  `json:"event_id"`
	EventType     string                  `json:"event_type"`
	SchemaVersion int                     `json:"schema_version"`
	OccurredAt    string                  `json:"occurred_at"`
	Payload       AgentUninstalledPayload `json:"payload"`
}

// BuildAgentUninstalledEvent builds an idempotent uninstall event for FLEET_EVENTS.
func BuildAgentUninstalledEvent(payload AgentUninstalledPayload, occurredAt time.Time) (AgentUninstalledEvent, error) {
	payload.AgentID = strings.TrimSpace(payload.AgentID)
	payload.EnrollmentID = strings.TrimSpace(payload.EnrollmentID)
	payload.NodeID = strings.TrimSpace(payload.NodeID)
	payload.Reason = strings.TrimSpace(payload.Reason)
	payload.AgentVersion = strings.TrimSpace(payload.AgentVersion)
	if payload.AgentID == "" || payload.EnrollmentID == "" {
		return AgentUninstalledEvent{}, errors.New("agent_id and enrollment_id are required")
	}
	if payload.Reason == "" {
		payload.Reason = "AGENT_UNINSTALLED"
	}
	if occurredAt.IsZero() {
		occurredAt = time.Now().UTC()
	} else {
		occurredAt = occurredAt.UTC()
	}
	eventID := "uninstall:" + payload.AgentID + ":" + payload.EnrollmentID
	return AgentUninstalledEvent{
		EventID:       eventID,
		EventType:     SubjectAgentUninstalled,
		SchemaVersion: 1,
		OccurredAt:    occurredAt.Format(time.RFC3339Nano),
		Payload:       payload,
	}, nil
}

// PublishAgentUninstalled publishes an idempotent agent-uninstalled fact to FLEET_EVENTS.
func (c *Client) PublishAgentUninstalled(ctx context.Context, evt AgentUninstalledEvent) error {
	if c == nil || c.js == nil {
		return errors.New("JetStream client is not initialized")
	}
	if strings.TrimSpace(evt.EventID) == "" || strings.TrimSpace(evt.Payload.AgentID) == "" {
		return errors.New("uninstall event_id and agent_id are required")
	}
	raw, err := json.Marshal(evt)
	if err != nil {
		return fmt.Errorf("marshal uninstall event: %w", err)
	}
	if _, err := c.js.Publish(ctx, SubjectAgentUninstalled, raw, jetstream.WithMsgID(evt.EventID)); err != nil {
		return fmt.Errorf("publish uninstall event: %w", err)
	}
	return nil
}

// PublishAgentStale publishes a fleet.agent.stale event with JetStream MsgID deduplication.
func (c *Client) PublishAgentStale(ctx context.Context, eventID string, payload []byte) error {
	if c == nil || c.js == nil {
		return nil
	}
	_, err := c.js.Publish(ctx, SubjectAgentStale, payload, jetstream.WithMsgID(eventID))
	return err
}
