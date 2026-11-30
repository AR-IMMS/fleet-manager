package usecase

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
)

// EnrollmentDispatcher forwards committed events; business logic never polls Core.
type EnrollmentDispatcher struct {
	Store     port.EnrollmentOutbox
	Publisher port.EnrollmentEventPublisher
	Logger    *slog.Logger
}

// Run drains a bounded queue, then waits before checking for due deliveries.
func (d EnrollmentDispatcher) Run(ctx context.Context) {
	for ctx.Err() == nil {
		if d.deliverOne(ctx) {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

// deliverOne returns true when a record was claimed, even if publication failed.
func (d EnrollmentDispatcher) deliverOne(ctx context.Context) bool {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		d.Logger.Warn("enrollment lease identity unavailable")
		return false
	}
	owner := hex.EncodeToString(nonce[:])
	event, err := d.Store.Claim(ctx, time.Now().UTC(), 30*time.Second, owner)
	if err != nil {
		d.Logger.Warn("enrollment outbox claim failed")
		return false
	}
	if event == nil {
		return false
	}
	invocation, err := d.Publisher.Publish(ctx, *event)
	if err != nil {
		d.Logger.Warn("enrollment event submission failed", "event_id", event.EventID)
		if err = d.Store.Release(ctx, event.EventID, owner, time.Now().UTC().Add(5*time.Second)); err != nil {
			d.Logger.Warn("enrollment outbox release failed")
		}
		return true
	}
	if err = d.Store.MarkDelivered(ctx, event.EventID, owner, invocation, time.Now().UTC()); err != nil {
		d.Logger.Warn("enrollment outbox acknowledgement failed")
	}
	return true
}
