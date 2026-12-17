package app

import (
	"context"
	"log/slog"
	"sync"
	"time"

	rolloutusecase "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/usecase"
	rolloutdomain "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
)

type periodicDriftSweeper struct {
	drift        rolloutusecase.DriftReconcilerUseCase
	advanceWaves func(context.Context) (int, error)
	interval     time.Duration
	isLeader     func() bool
	logger       *slog.Logger
	cancel       context.CancelFunc
	stopOnce     sync.Once
	done         chan struct{}
}

func startPeriodicDriftSweeper(ctx context.Context, drift rolloutusecase.DriftReconcilerUseCase, advanceWaves func(context.Context) (int, error), interval time.Duration, isLeader func() bool, logger *slog.Logger) *periodicDriftSweeper {
	if interval <= 0 {
		interval = rolloutdomain.DefaultDriftSweepInterval
	}
	runCtx, cancel := context.WithCancel(ctx)
	s := &periodicDriftSweeper{
		drift:        drift,
		advanceWaves: advanceWaves,
		interval:     interval,
		isLeader:     isLeader,
		logger:       logger,
		cancel:       cancel,
		done:         make(chan struct{}),
	}
	go s.run(runCtx)
	return s
}

func (s *periodicDriftSweeper) run(ctx context.Context) {
	defer close(s.done)
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if s.isLeader != nil && !s.isLeader() {
				continue
			}
			sweepCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			count, err := s.drift.RunPeriodicSweep(sweepCtx)
			if s.advanceWaves != nil {
				if progressed, waveErr := s.advanceWaves(sweepCtx); waveErr != nil && s.logger != nil {
					s.logger.Warn("staged deployment progression sweep failed", "error", waveErr)
				} else if progressed > 0 && s.logger != nil {
					s.logger.Info("staged deployment progression updated deployments", "count", progressed)
				}
			}
			cancel()
			if err != nil && s.logger != nil {
				s.logger.Warn("periodic policy drift sweep failed", "error", err)
			} else if count > 0 && s.logger != nil {
				s.logger.Info("periodic policy drift sweep reconciled agents", "count", count)
			}
		}
	}
}

func (s *periodicDriftSweeper) Stop(ctx context.Context) error {
	s.stopOnce.Do(func() {
		if s.cancel != nil {
			s.cancel()
		}
	})
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
