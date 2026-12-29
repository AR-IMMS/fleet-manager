package port

import (
	"context"
	"time"
)

// UninstallEventRecord represents a durable self-uninstall event persisted in
// MongoDB alongside revocation for reliable JetStream delivery.
type UninstallEventRecord struct {
	EnrollmentID string
	AgentID      string
	NodeID       string
	Reason       string
	AgentVersion string
	Purge        bool
	OccurredAt   time.Time
}

// UninstallEventStore queries and marks publication of committed self-uninstall events.
type UninstallEventStore interface {
	ListUnpublishedUninstalls(ctx context.Context, limit int) ([]UninstallEventRecord, error)
	MarkUninstallEventPublished(ctx context.Context, enrollmentID string, publishedAt time.Time) error
}

// UninstallEventPublisher publishes committed self-uninstall events to NATS JetStream.
type UninstallEventPublisher interface {
	PublishAgentUninstalled(ctx context.Context, evt UninstallEventRecord) error
}
