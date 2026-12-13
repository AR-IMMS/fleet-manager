package port

import (
	"context"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// EnrollmentEventStore queries and marks publication of completed enrollments.
type EnrollmentEventStore interface {
	ListUnpublishedEnrollments(ctx context.Context, limit int) ([]domain.EnrollmentCompleted, error)
	MarkEnrollmentEventPublished(ctx context.Context, enrollmentID string, publishedAt time.Time) error
}

// EnrollmentEventPublisher publishes committed enrollment events to Core.
type EnrollmentEventPublisher interface {
	Publish(ctx context.Context, event domain.EnrollmentCompleted) error
}
