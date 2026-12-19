package nats

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// AgentHardwareData holds normalized host hardware metadata reported by an Agent.
type AgentHardwareData struct {
	AgentID      string   `json:"agent_id"`
	SerialNumber string   `json:"serial_number,omitempty"`
	CPUArch      string   `json:"cpu_arch,omitempty"`
	PrimaryIP    string   `json:"primary_ip,omitempty"`
	IPAddresses  []string `json:"ip_addresses,omitempty"`
	OS           string   `json:"os,omitempty"`
	OSVersion    string   `json:"os_version,omitempty"`
	Vendor       string   `json:"vendor,omitempty"`
	Hostname     string   `json:"hostname,omitempty"`
	ObservedAt   string   `json:"observed_at"`
}

// AgentHardwareEvent is the JetStream event published when an Agent reports host hardware metadata.
type AgentHardwareEvent struct {
	EventID       string            `json:"event_id"`
	EventType     string            `json:"event_type"`
	SchemaVersion int               `json:"schema_version"`
	OccurredAt    string            `json:"occurred_at"`
	Data          AgentHardwareData `json:"data"`
}

// BuildAgentHardwareEvent builds a deterministic idempotent hardware-updated event.
func BuildAgentHardwareEvent(data AgentHardwareData, observedAt time.Time) (AgentHardwareEvent, error) {
	agentID := strings.TrimSpace(data.AgentID)
	if agentID == "" {
		return AgentHardwareEvent{}, errors.New("agent_id is required")
	}
	if observedAt.IsZero() {
		observedAt = time.Now().UTC()
	} else {
		observedAt = observedAt.UTC()
	}
	data.AgentID = agentID
	data.ObservedAt = observedAt.Format(time.RFC3339Nano)

	sum := sha256.Sum256([]byte(strings.Join([]string{
		data.AgentID,
		data.SerialNumber,
		data.CPUArch,
		data.PrimaryIP,
		strings.Join(data.IPAddresses, ","),
		data.OS,
		data.OSVersion,
		data.Vendor,
		data.Hostname,
	}, "|")))
	eventID := "hardware:" + agentID + ":" + hex.EncodeToString(sum[:8])

	return AgentHardwareEvent{
		EventID:       eventID,
		EventType:     SubjectAgentHardwareUpdated,
		SchemaVersion: 1,
		OccurredAt:    observedAt.Format(time.RFC3339Nano),
		Data:          data,
	}, nil
}

// PublishAgentHardware publishes an idempotent hardware update event to FLEET_EVENTS.
func (c *Client) PublishAgentHardware(ctx context.Context, evt AgentHardwareEvent) error {
	if c == nil || c.js == nil {
		return errors.New("JetStream client is not initialized")
	}
	if strings.TrimSpace(evt.EventID) == "" || strings.TrimSpace(evt.Data.AgentID) == "" {
		return errors.New("hardware event_id and agent_id are required")
	}
	payload, err := json.Marshal(evt)
	if err != nil {
		return fmt.Errorf("marshal hardware event: %w", err)
	}
	if _, err := c.js.Publish(ctx, SubjectAgentHardwareUpdated, payload, jetstream.WithMsgID(evt.EventID)); err != nil {
		return fmt.Errorf("publish hardware event: %w", err)
	}
	return nil
}
