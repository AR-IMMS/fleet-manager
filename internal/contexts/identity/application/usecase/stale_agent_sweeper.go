package usecase

import (
	"context"
	"log/slog"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

const (
	DefaultStaleAgentThreshold = 24 * time.Hour
	DefaultStaleSweepInterval  = 5 * time.Minute
	defaultStaleSweepBatch     = 200
)

// StaleAgentStore marks silent agents STALE while skipping live agents across replicas.
type StaleAgentStore interface {
	MarkStaleAgents(ctx context.Context, cutoff, now time.Time, isLive func(context.Context, string) bool, limit int) ([]domain.StaleAgentRecord, error)
}

// StaleAgentSweeperUseCase periodically marks agents silent beyond Threshold as STALE
// (e.g., hosts reinstalled without running uninstall), skipping agents with live sessions
// on any replica via IsAgentLive.
type StaleAgentSweeperUseCase struct {
	Store       StaleAgentStore
	IsAgentLive func(ctx context.Context, agentID string) bool
	Threshold   time.Duration
	Interval    time.Duration
	BatchSize   int
	IsLeader    func() bool
	OnStale     func(ctx context.Context, record domain.StaleAgentRecord)
	Now         func() time.Time
	Logger      *slog.Logger
}

// SweepOnce executes a single stale-agent detection pass and emits OnStale for each transition.
func (s StaleAgentSweeperUseCase) SweepOnce(ctx context.Context) (int, error) {
	if s.Store == nil {
		return 0, nil
	}
	if s.IsLeader != nil && !s.IsLeader() {
		return 0, nil
	}
	nowFn := s.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	threshold := s.Threshold
	if threshold <= 0 {
		threshold = DefaultStaleAgentThreshold
	}
	batch := s.BatchSize
	if batch <= 0 {
		batch = defaultStaleSweepBatch
	}
	now := nowFn().UTC()
	cutoff := now.Add(-threshold)

	marked, err := s.Store.MarkStaleAgents(ctx, cutoff, now, s.IsAgentLive, batch)
	if s.OnStale != nil {
		for _, rec := range marked {
			s.OnStale(ctx, rec)
		}
	}
	return len(marked), err
}

// Run ticks every Interval until ctx is canceled.
func (s StaleAgentSweeperUseCase) Run(ctx context.Context) {
	interval := s.Interval
	if interval <= 0 {
		interval = DefaultStaleSweepInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sweepCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			count, err := s.SweepOnce(sweepCtx)
			cancel()
			if err != nil && ctx.Err() == nil && s.Logger != nil {
				s.Logger.Warn("stale agent sweep failed", "error", err)
			} else if count > 0 && s.Logger != nil {
				s.Logger.Info("marked silent agents as STALE", "count", count)
			}
		}
	}
}
