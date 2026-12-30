package app

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

const defaultWaveTriggerDebounce = 50 * time.Millisecond

// waveProgressionTrigger coalesces bursts of OpAMP status reports into a single
// leader-gated call to advanceWaves so canary/rolling deployments advance promptly
// without thundering-herd database queries.
type waveProgressionTrigger struct {
	advanceWaves func(context.Context) (int, error)
	isLeader     func() bool
	debounce     time.Duration
	logger       *slog.Logger

	signalCh chan struct{}
	cancel   context.CancelFunc
	stopOnce sync.Once
	done     chan struct{}
}

func startWaveProgressionTrigger(
	ctx context.Context,
	advanceWaves func(context.Context) (int, error),
	isLeader func() bool,
	debounce time.Duration,
	logger *slog.Logger,
) *waveProgressionTrigger {
	if debounce <= 0 {
		debounce = defaultWaveTriggerDebounce
	}
	runCtx, cancel := context.WithCancel(ctx)
	t := &waveProgressionTrigger{
		advanceWaves: advanceWaves,
		isLeader:     isLeader,
		debounce:     debounce,
		logger:       logger,
		signalCh:     make(chan struct{}, 1),
		cancel:       cancel,
		done:         make(chan struct{}),
	}
	go t.run(runCtx)
	return t
}

// Signal schedules an event-driven wave progression pass without blocking callers.
func (t *waveProgressionTrigger) Signal() {
	if t == nil {
		return
	}
	select {
	case t.signalCh <- struct{}{}:
	default:
	}
}

func (t *waveProgressionTrigger) run(ctx context.Context) {
	defer close(t.done)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.signalCh:
			timer := time.NewTimer(t.debounce)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			// Drain any duplicate signal queued during debounce before running.
			select {
			case <-t.signalCh:
			default:
			}
			if t.isLeader != nil && !t.isLeader() {
				continue
			}
			if t.advanceWaves == nil {
				continue
			}
			runCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			progressed, err := t.advanceWaves(runCtx)
			cancel()
			if err != nil && ctx.Err() == nil && t.logger != nil {
				t.logger.Warn("event-driven wave progression failed", "error", err)
			} else if progressed > 0 && t.logger != nil {
				t.logger.Info("event-driven wave progression updated deployments", "count", progressed)
			}
		}
	}
}

func (t *waveProgressionTrigger) Stop(ctx context.Context) error {
	if t == nil {
		return nil
	}
	t.stopOnce.Do(func() {
		if t.cancel != nil {
			t.cancel()
		}
	})
	select {
	case <-t.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
