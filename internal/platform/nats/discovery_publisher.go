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

// DiscoveryStackPayload describes one stack or container workload observed by an Agent.
type DiscoveryStackPayload struct {
	Stack         string   `json:"stack"`
	Supported     bool     `json:"supported"`
	Source        string   `json:"source"`
	Confidence    string   `json:"confidence"`
	RuntimeEnv    string   `json:"runtime_env,omitempty"`
	Signals       []string `json:"signals,omitempty"`
	RuleID        string   `json:"rule_id,omitempty"`
	Priority      int      `json:"priority,omitempty"`
	TemplateHint  string   `json:"template_hint,omitempty"`
	Name          string   `json:"name,omitempty"`
	Image         string   `json:"image,omitempty"`
	ContainerName string   `json:"container_name,omitempty"`
	EndpointHint  string   `json:"endpoint_hint,omitempty"`
	Ports         []int    `json:"ports,omitempty"`
}

// DiscoveryTemplateRef describes a recommended monitoring template matching detected stacks.
type DiscoveryTemplateRef struct {
	TemplateID string `json:"template_id"`
	Name       string `json:"name"`
	Stack      string `json:"stack"`
	Signal     string `json:"signal"`
}

// AgentDiscoveryData is the payload carried in fleet.agent.discovery_updated events.
type AgentDiscoveryData struct {
	AgentID              string                  `json:"agent_id"`
	DockerAccess         string                  `json:"docker_access"`
	DetectedStacks       []DiscoveryStackPayload `json:"detected_stacks"`
	RecommendedTemplates []DiscoveryTemplateRef  `json:"recommended_templates"`
	ScannedAt            string                  `json:"scanned_at"`
}

// AgentDiscoveryEvent is the JetStream envelope published on fleet.agent.discovery_updated.
type AgentDiscoveryEvent struct {
	EventID       string             `json:"event_id"`
	EventType     string             `json:"event_type"`
	SchemaVersion int                `json:"schema_version"`
	OccurredAt    string             `json:"occurred_at"`
	Data          AgentDiscoveryData `json:"data"`
}

// BuildAgentDiscoveryEvent builds an idempotent discovery-updated event for FLEET_EVENTS.
func BuildAgentDiscoveryEvent(data AgentDiscoveryData, scannedAt time.Time) (AgentDiscoveryEvent, error) {
	agentID := strings.TrimSpace(data.AgentID)
	if agentID == "" {
		return AgentDiscoveryEvent{}, errors.New("agent_id is required")
	}
	if scannedAt.IsZero() {
		scannedAt = time.Now().UTC()
	} else {
		scannedAt = scannedAt.UTC()
	}
	data.AgentID = agentID
	data.ScannedAt = scannedAt.Format(time.RFC3339Nano)
	if data.DetectedStacks == nil {
		data.DetectedStacks = []DiscoveryStackPayload{}
	}
	if data.RecommendedTemplates == nil {
		data.RecommendedTemplates = []DiscoveryTemplateRef{}
	}

	canonical, _ := json.Marshal(struct {
		AgentID              string                  `json:"agent_id"`
		DockerAccess         string                  `json:"docker_access"`
		DetectedStacks       []DiscoveryStackPayload `json:"detected_stacks"`
		RecommendedTemplates []DiscoveryTemplateRef  `json:"recommended_templates"`
	}{
		AgentID:              data.AgentID,
		DockerAccess:         data.DockerAccess,
		DetectedStacks:       data.DetectedStacks,
		RecommendedTemplates: data.RecommendedTemplates,
	})
	sum := sha256.Sum256(canonical)
	eventID := "discovery:" + agentID + ":" + hex.EncodeToString(sum[:8])

	return AgentDiscoveryEvent{
		EventID:       eventID,
		EventType:     SubjectAgentDiscoveryUpdated,
		SchemaVersion: 1,
		OccurredAt:    scannedAt.Format(time.RFC3339Nano),
		Data:          data,
	}, nil
}

// PublishAgentDiscoveryUpdated publishes an idempotent discovery event to FLEET_EVENTS.
func (c *Client) PublishAgentDiscoveryUpdated(ctx context.Context, evt AgentDiscoveryEvent) error {
	if c == nil || c.js == nil {
		return errors.New("JetStream client is not initialized")
	}
	if strings.TrimSpace(evt.EventID) == "" || strings.TrimSpace(evt.Data.AgentID) == "" {
		return errors.New("discovery event_id and agent_id are required")
	}
	raw, err := json.Marshal(evt)
	if err != nil {
		return fmt.Errorf("marshal discovery event: %w", err)
	}
	if _, err := c.js.Publish(ctx, SubjectAgentDiscoveryUpdated, raw, jetstream.WithMsgID(evt.EventID)); err != nil {
		return fmt.Errorf("publish discovery event: %w", err)
	}
	return nil
}
