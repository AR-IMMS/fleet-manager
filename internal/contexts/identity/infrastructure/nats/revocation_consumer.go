package nats

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	platformnats "github.com/AR-IMMS/fleet-manager/internal/platform/nats"
	"github.com/nats-io/nats.go/jetstream"
)

type revocationEnvelope struct {
	Payload *revocationFields `json:"payload"`
	revocationFields
}

type revocationFields struct {
	AgentID      string `json:"agent_id"`
	EnrollmentID string `json:"enrollment_id"`
	NodeID       string `json:"node_id"`
	Reason       string `json:"reason"`
}

type revocationOutcome int

const (
	outcomeAck revocationOutcome = iota
	outcomeNak
	outcomeTerm
)

const defaultRevocationDurableName = "fleet-manager-revocation"

// RevocationConsumer subscribes to fleet.agent.revoked on FLEET_EVENTS and
// executes idempotent agent revocation and OpAMP disconnection.
type RevocationConsumer struct {
	js          jetstream.JetStream
	executor    port.RevokeAgentExecutor
	logger      *slog.Logger
	durableName string
	cc          jetstream.ConsumeContext
}

// NewRevocationConsumer constructs a JetStream revocation consumer using the production durable name.
func NewRevocationConsumer(
	js jetstream.JetStream,
	executor port.RevokeAgentExecutor,
	logger *slog.Logger,
) *RevocationConsumer {
	return &RevocationConsumer{
		js:          js,
		executor:    executor,
		logger:      logger,
		durableName: defaultRevocationDurableName,
	}
}

// WithDurableName overrides the JetStream durable consumer name before Start is called (used to isolate tests).
func (c *RevocationConsumer) WithDurableName(name string) *RevocationConsumer {
	if c != nil {
		if trimmed := strings.TrimSpace(name); trimmed != "" {
			c.durableName = trimmed
		}
	}
	return c
}

// Start creates or binds the durable JetStream consumer and begins consuming.
func (c *RevocationConsumer) Start(ctx context.Context) error {
	if ctx == nil || c == nil || c.js == nil || c.executor == nil {
		return errors.New("revocation consumer dependencies are incomplete")
	}
	durable := c.durableName
	if durable == "" {
		durable = defaultRevocationDurableName
	}
	cons, err := c.js.CreateOrUpdateConsumer(ctx, platformnats.StreamEvents, jetstream.ConsumerConfig{
		Durable:       durable,
		FilterSubject: platformnats.SubjectAgentRevoked,
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       30 * time.Second,
		MaxDeliver:    10,
	})
	if err != nil {
		return fmt.Errorf("ensure revocation consumer: %w", err)
	}
	cc, err := cons.Consume(func(msg jetstream.Msg) {
		msgCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		switch c.handleMessage(msgCtx, msg.Data()) {
		case outcomeAck:
			_ = msg.Ack()
		case outcomeTerm:
			_ = msg.Term()
		default:
			_ = msg.NakWithDelay(5 * time.Second)
		}
	})
	if err != nil {
		return fmt.Errorf("consume revocation events: %w", err)
	}
	c.cc = cc
	return nil
}

// Stop stops the active JetStream consumer cleanly.
func (c *RevocationConsumer) Stop(_ context.Context) error {
	if c == nil || c.cc == nil {
		return nil
	}
	c.cc.Stop()
	return nil
}

func (c *RevocationConsumer) handleMessage(ctx context.Context, raw []byte) revocationOutcome {
	cmd, err := parseRevocationCommand(raw)
	if err != nil {
		if c.logger != nil {
			c.logger.Warn("dropping malformed revocation event", "error", err)
		}
		return outcomeTerm
	}
	if err := c.executor.Execute(ctx, cmd); err != nil {
		if errors.Is(err, domain.ErrEnrollmentConflict) {
			if c.logger != nil {
				c.logger.Warn("revocation event failed permanent validation", "node_id", cmd.NodeID, "error", err)
			}
			return outcomeTerm
		}
		if c.logger != nil {
			c.logger.Warn("revocation execution transient failure", "node_id", cmd.NodeID, "error", err)
		}
		return outcomeNak
	}
	return outcomeAck
}

func parseRevocationCommand(raw []byte) (port.RevokeAgentCommand, error) {
	var env revocationEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return port.RevokeAgentCommand{}, err
	}
	fields := env.revocationFields
	if env.Payload != nil {
		fields = *env.Payload
	}
	cmd := port.RevokeAgentCommand{
		AgentID:      strings.TrimSpace(fields.AgentID),
		EnrollmentID: strings.TrimSpace(fields.EnrollmentID),
		NodeID:       strings.TrimSpace(fields.NodeID),
		Reason:       strings.TrimSpace(fields.Reason),
	}
	if cmd.NodeID == "" && cmd.AgentID == "" {
		return port.RevokeAgentCommand{}, errors.New("revocation payload missing node_id and agent_id")
	}
	return cmd, nil
}
