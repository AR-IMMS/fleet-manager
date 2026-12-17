package usecase

import (
	"context"
	"log/slog"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
)

const (
	defaultEnrollmentSweepInterval = 10 * time.Second
	defaultEnrollmentSweepBatch    = 100
)

// EnrollmentEventSweeper republishes any committed enrollments whose immediate
// JetStream publish failed or has not yet recorded event_published_at.
type EnrollmentEventSweeper struct {
	Store     port.EnrollmentEventStore
	Publisher port.EnrollmentEventPublisher
	IsLeader  func() bool
	Interval  time.Duration
	BatchSize int
	Now       func() time.Time
	Logger    *slog.Logger
}

// Run sweeps immediately and then on Interval until ctx is cancelled.
func (s EnrollmentEventSweeper) Run(ctx context.Context) {
	if s.Store == nil || s.Publisher == nil {
		return
	}
	interval := s.Interval
	if interval <= 0 {
		interval = defaultEnrollmentSweepInterval
	}
	s.SweepOnce(ctx)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.SweepOnce(ctx)
		}
	}
}

// SweepOnce publishes pending enrollment completion events and marks event_published_at.
func (s EnrollmentEventSweeper) SweepOnce(ctx context.Context) int {
	if s.Store == nil || s.Publisher == nil || ctx.Err() != nil {
		return 0
	}
	if s.IsLeader != nil && !s.IsLeader() {
		return 0
	}
	limit := s.BatchSize
	if limit <= 0 {
		limit = defaultEnrollmentSweepBatch
	}
	events, err := s.Store.ListUnpublishedEnrollments(ctx, limit)
	if err != nil {
		if s.Logger != nil {
			s.Logger.Warn("enrollment event sweep list failed", "error", err)
		}
		return 0
	}
	published := 0
	for _, ev := range events {
		if ctx.Err() != nil {
			return published
		}
		if err := s.Publisher.Publish(ctx, ev); err != nil {
			if s.Logger != nil {
				s.Logger.Warn("enrollment event sweep publish failed", "event_id", ev.EventID, "error", err)
			}
			continue
		}
		if err := s.Store.MarkEnrollmentEventPublished(ctx, ev.Data.FleetBindingID, now(s.Now)); err != nil {
			if s.Logger != nil {
				s.Logger.Warn("enrollment event mark published failed", "enrollment_id", ev.Data.FleetBindingID, "error", err)
			}
			continue
		}
		published++
	}
	return published
}
