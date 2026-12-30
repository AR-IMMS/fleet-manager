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

// AgentConnectivityChangedData is the payload emitted on edge-triggered ONLINE/OFFLINE transitions.
type AgentConnectivityChangedData struct {
	AgentID      string  `json:"agent_id"`
	EnrollmentID string  `json:"enrollment_id"`
	Connectivity string  `json:"connectivity"`
	LastSeenAt   *string `json:"last_seen_at"`
	OccurredAt   string  `json:"occurred_at"`
}

// AgentConnectivityChangedEvent is published to fleet.agent.connectivity_changed.
type AgentConnectivityChangedEvent struct {
	EventID       string                       `json:"event_id"`
	EventType     string                       `json:"event_type"`
	SchemaVersion int                          `json:"schema_version"`
	OccurredAt    string                       `json:"occurred_at"`
	AgentID       string                       `json:"agent_id"`
	Data          AgentConnectivityChangedData `json:"data"`
}

// AgentAssignmentUpdatedData is the payload emitted when an agent assignment changes state.
type AgentAssignmentUpdatedData struct {
	AgentID           string `json:"agent_id"`
	DesiredRevisionID string `json:"desired_revision_id"`
	State             string `json:"state"`
	ManagedBy         string `json:"managed_by"`
	LastError         string `json:"last_error,omitempty"`
	OccurredAt        string `json:"occurred_at"`
}

// AgentAssignmentUpdatedEvent is published to fleet.agent.assignment_updated.
type AgentAssignmentUpdatedEvent struct {
	EventID       string                     `json:"event_id"`
	EventType     string                     `json:"event_type"`
	SchemaVersion int                        `json:"schema_version"`
	OccurredAt    string                     `json:"occurred_at"`
	AgentID       string                     `json:"agent_id"`
	Data          AgentAssignmentUpdatedData `json:"data"`
}

// InvitationChangedData is the payload emitted when an invitation is created or cancelled.
type InvitationChangedData struct {
	InvitationID string `json:"invitation_id"`
	NodeID       string `json:"node_id"`
	Status       string `json:"status"`
	OccurredAt   string `json:"occurred_at"`
}

// InvitationChangedEvent is published to fleet.invitation.changed.
type InvitationChangedEvent struct {
	EventID       string                `json:"event_id"`
	EventType     string                `json:"event_type"`
	SchemaVersion int                   `json:"schema_version"`
	OccurredAt    string                `json:"occurred_at"`
	InvitationID  string                `json:"invitation_id"`
	Data          InvitationChangedData `json:"data"`
}

// BuildAgentConnectivityChangedEvent validates and builds an edge-triggered connectivity event.
func BuildAgentConnectivityChangedEvent(
	agentID, enrollmentID, connectivity string,
	lastSeenAt, occurredAt time.Time,
) (AgentConnectivityChangedEvent, error) {
	agentID = strings.TrimSpace(agentID)
	enrollmentID = strings.TrimSpace(enrollmentID)
	connectivity = strings.ToUpper(strings.TrimSpace(connectivity))
	if agentID == "" || (connectivity != "ONLINE" && connectivity != "OFFLINE") {
		return AgentConnectivityChangedEvent{}, errors.New("agent_id and ONLINE/OFFLINE connectivity are required")
	}
	if occurredAt.IsZero() {
		occurredAt = time.Now().UTC()
	} else {
		occurredAt = occurredAt.UTC()
	}
	ts := occurredAt.Format(time.RFC3339Nano)
	var lastSeenPtr *string
	if !lastSeenAt.IsZero() {
		formatted := lastSeenAt.UTC().Format(time.RFC3339Nano)
		lastSeenPtr = &formatted
	}
	eventID := fmt.Sprintf("conn:%s:%s:%s:%d", agentID, enrollmentID, connectivity, occurredAt.UnixMilli())
	return AgentConnectivityChangedEvent{
		EventID:       eventID,
		EventType:     SubjectAgentConnectivityChanged,
		SchemaVersion: 1,
		OccurredAt:    ts,
		AgentID:       agentID,
		Data: AgentConnectivityChangedData{
			AgentID:      agentID,
			EnrollmentID: enrollmentID,
			Connectivity: connectivity,
			LastSeenAt:   lastSeenPtr,
			OccurredAt:   ts,
		},
	}, nil
}

// BuildAgentAssignmentUpdatedEvent validates and builds an assignment update event.
func BuildAgentAssignmentUpdatedEvent(
	agentID, desiredRevisionID, state, managedBy, lastError string,
	version int64,
	occurredAt time.Time,
) (AgentAssignmentUpdatedEvent, error) {
	agentID = strings.TrimSpace(agentID)
	state = strings.ToUpper(strings.TrimSpace(state))
	managedBy = strings.ToUpper(strings.TrimSpace(managedBy))
	if agentID == "" || state == "" {
		return AgentAssignmentUpdatedEvent{}, errors.New("agent_id and state are required")
	}
	if occurredAt.IsZero() {
		occurredAt = time.Now().UTC()
	} else {
		occurredAt = occurredAt.UTC()
	}
	ts := occurredAt.Format(time.RFC3339Nano)
	eventID := fmt.Sprintf("assign:%s:%d:%s", agentID, version, state)
	return AgentAssignmentUpdatedEvent{
		EventID:       eventID,
		EventType:     SubjectAgentAssignmentUpdated,
		SchemaVersion: 1,
		OccurredAt:    ts,
		AgentID:       agentID,
		Data: AgentAssignmentUpdatedData{
			AgentID:           agentID,
			DesiredRevisionID: strings.TrimSpace(desiredRevisionID),
			State:             state,
			ManagedBy:         managedBy,
			LastError:         strings.TrimSpace(lastError),
			OccurredAt:        ts,
		},
	}, nil
}

// BuildInvitationChangedEvent validates and builds an invitation lifecycle event with node_id.
func BuildInvitationChangedEvent(
	invitationID, nodeID, status string,
	occurredAt time.Time,
) (InvitationChangedEvent, error) {
	invitationID = strings.TrimSpace(invitationID)
	nodeID = strings.TrimSpace(nodeID)
	status = strings.ToUpper(strings.TrimSpace(status))
	if invitationID == "" || nodeID == "" || status == "" {
		return InvitationChangedEvent{}, errors.New("invitation_id, node_id, and status are required")
	}
	if occurredAt.IsZero() {
		occurredAt = time.Now().UTC()
	} else {
		occurredAt = occurredAt.UTC()
	}
	ts := occurredAt.Format(time.RFC3339Nano)
	eventID := fmt.Sprintf("inv:%s:%s", invitationID, status)
	return InvitationChangedEvent{
		EventID:       eventID,
		EventType:     SubjectInvitationChanged,
		SchemaVersion: 1,
		OccurredAt:    ts,
		InvitationID:  invitationID,
		Data: InvitationChangedData{
			InvitationID: invitationID,
			NodeID:       nodeID,
			Status:       status,
			OccurredAt:   ts,
		},
	}, nil
}

// PublishAgentConnectivityChanged publishes an edge-triggered connectivity event to FLEET_EVENTS.
func (c *Client) PublishAgentConnectivityChanged(ctx context.Context, evt AgentConnectivityChangedEvent) error {
	return c.publishRealtimeJSON(ctx, SubjectAgentConnectivityChanged, evt.EventID, evt)
}

// PublishAgentAssignmentUpdated publishes an assignment transition event to FLEET_EVENTS.
func (c *Client) PublishAgentAssignmentUpdated(ctx context.Context, evt AgentAssignmentUpdatedEvent) error {
	return c.publishRealtimeJSON(ctx, SubjectAgentAssignmentUpdated, evt.EventID, evt)
}

// PublishInvitationChanged publishes an invitation lifecycle event to FLEET_EVENTS.
func (c *Client) PublishInvitationChanged(ctx context.Context, evt InvitationChangedEvent) error {
	return c.publishRealtimeJSON(ctx, SubjectInvitationChanged, evt.EventID, evt)
}

func (c *Client) publishRealtimeJSON(ctx context.Context, subject, eventID string, evt any) error {
	if c == nil || c.js == nil {
		return errors.New("JetStream client is not initialized")
	}
	if strings.TrimSpace(eventID) == "" {
		return errors.New("event_id is required")
	}
	raw, err := json.Marshal(evt)
	if err != nil {
		return fmt.Errorf("marshal %s: %w", subject, err)
	}
	if _, err := c.js.Publish(ctx, subject, raw, jetstream.WithMsgID(eventID)); err != nil {
		return fmt.Errorf("publish %s: %w", subject, err)
	}
	return nil
}
