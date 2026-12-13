package nats

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	platformnats "github.com/AR-IMMS/fleet-manager/internal/platform/nats"
	"github.com/nats-io/nats.go/jetstream"
)

// EnrollmentPublisher publishes committed fleet.enrollment.completed facts to
// the FLEET_EVENTS JetStream stream using Nats-Msg-Id deduplication.
type EnrollmentPublisher struct {
	js jetstream.JetStream
}

var _ port.EnrollmentEventPublisher = (*EnrollmentPublisher)(nil)

// NewEnrollmentPublisher constructs a JetStream publisher for enrollment events.
func NewEnrollmentPublisher(js jetstream.JetStream) *EnrollmentPublisher {
	return &EnrollmentPublisher{js: js}
}

// Publish emits event onto fleet.enrollment.completed with FleetBindingID as MsgID.
func (p *EnrollmentPublisher) Publish(ctx context.Context, event domain.EnrollmentCompleted) error {
	if ctx == nil || p == nil || p.js == nil {
		return errors.New("enrollment publisher is not initialized")
	}
	payload, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("marshal enrollment completed event: %w", err)
	}
	msgID := event.Data.FleetBindingID
	if msgID == "" {
		msgID = event.EventID
	}
	if _, err := p.js.Publish(
		ctx,
		platformnats.SubjectEnrollmentCompleted,
		payload,
		jetstream.WithMsgID(msgID),
	); err != nil {
		return fmt.Errorf("publish %s: %w", platformnats.SubjectEnrollmentCompleted, err)
	}
	return nil
}
