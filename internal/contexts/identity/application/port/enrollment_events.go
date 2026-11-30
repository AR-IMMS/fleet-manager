package port

import (
	"context"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// EnrollmentOutbox is a delivery queue, not a second source of identity state.
type EnrollmentOutbox interface {
	Claim(context.Context, time.Time, time.Duration, string) (*domain.EnrollmentCompleted, error)
	MarkDelivered(context.Context, string, string, string, time.Time) error
	Release(context.Context, string, string, time.Time) error
}

// EnrollmentEventPublisher returns the durable Restate invocation identity.
type EnrollmentEventPublisher interface {
	Publish(context.Context, domain.EnrollmentCompleted) (string, error)
}
