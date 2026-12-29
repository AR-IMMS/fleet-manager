package usecase

import (
	"context"
	"log/slog"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
)

const (
	defaultUninstallSweepInterval = 10 * time.Second
	defaultUninstallSweepBatch    = 100
)

// UninstallEventSweeper republishes any committed self-uninstall outbox entries
// whose immediate JetStream publish failed or has not yet recorded published_at.
type UninstallEventSweeper struct {
	Store     port.UninstallEventStore
	Publisher port.UninstallEventPublisher
	IsLeader  func() bool
	Interval  time.Duration
	BatchSize int
	Now       func() time.Time
	Logger    *slog.Logger
}

// Run sweeps immediately and then on Interval until ctx is cancelled.
func (s UninstallEventSweeper) Run(ctx context.Context) {
	if s.Store == nil || s.Publisher == nil {
		return
	}
	interval := s.Interval
	if interval <= 0 {
		interval = defaultUninstallSweepInterval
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

// SweepOnce publishes pending self-uninstall events and marks published_at.
func (s UninstallEventSweeper) SweepOnce(ctx context.Context) int {
	if s.Store == nil || s.Publisher == nil || ctx.Err() != nil {
		return 0
	}
	if s.IsLeader != nil && !s.IsLeader() {
		return 0
	}
	limit := s.BatchSize
	if limit <= 0 {
		limit = defaultUninstallSweepBatch
	}
	events, err := s.Store.ListUnpublishedUninstalls(ctx, limit)
	if err != nil {
		if s.Logger != nil {
			s.Logger.Warn("uninstall event sweep list failed", "error", err)
		}
		return 0
	}
	published := 0
	for _, ev := range events {
		if ctx.Err() != nil {
			return published
		}
		if err := s.Publisher.PublishAgentUninstalled(ctx, ev); err != nil {
			if s.Logger != nil {
				s.Logger.Warn("uninstall event sweep publish failed", "enrollment_id", ev.EnrollmentID, "agent_id", ev.AgentID, "error", err)
			}
			continue
		}
		if err := s.Store.MarkUninstallEventPublished(ctx, ev.EnrollmentID, now(s.Now)); err != nil {
			if s.Logger != nil {
				s.Logger.Warn("uninstall event mark published failed", "enrollment_id", ev.EnrollmentID, "error", err)
			}
			continue
		}
		published++
	}
	return published
}
