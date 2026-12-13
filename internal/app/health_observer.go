package app

import (
	"context"
	"log/slog"
	"sync"
	"time"

	identityport "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	opsusecase "github.com/AR-IMMS/fleet-manager/internal/contexts/operations/application/usecase"
)

type queuedHealthObserver struct {
	reconciler opsusecase.RestartHealthReconciler
	logger     *slog.Logger
	mu         sync.Mutex
	pending    []identityport.HealthReportEvent
	notify     chan struct{}
	stopped    bool
	runCtx     context.Context
	runCancel  context.CancelFunc
	stopOnce   sync.Once
	done       chan struct{}
}

func newQueuedHealthObserver(reconciler opsusecase.RestartHealthReconciler, logger *slog.Logger) *queuedHealthObserver {
	runCtx, runCancel := context.WithCancel(context.Background())
	o := &queuedHealthObserver{
		reconciler: reconciler,
		logger:     logger,
		notify:     make(chan struct{}, 1),
		runCtx:     runCtx,
		runCancel:  runCancel,
		done:       make(chan struct{}),
	}
	go o.run()
	return o
}

func (o *queuedHealthObserver) OnHealthReported(_ context.Context, event identityport.HealthReportEvent) {
	o.mu.Lock()
	if o.stopped {
		o.mu.Unlock()
		return
	}
	o.pending = append(o.pending, event)
	o.mu.Unlock()
	select {
	case o.notify <- struct{}{}:
	default:
	}
}

func (o *queuedHealthObserver) popNext() (identityport.HealthReportEvent, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.pending) == 0 {
		return identityport.HealthReportEvent{}, false
	}
	next := o.pending[0]
	o.pending = o.pending[1:]
	if len(o.pending) == 0 {
		o.pending = nil
	}
	return next, true
}

func (o *queuedHealthObserver) run() {
	defer close(o.done)
	for {
		for {
			if o.runCtx.Err() != nil {
				return
			}
			event, ok := o.popNext()
			if !ok {
				break
			}
			ctx, cancel := context.WithTimeout(o.runCtx, 5*time.Second)
			err := o.reconciler.OnHealthReported(ctx, event.AgentID.String(), event.Healthy, event.StartTimeUnixNano, event.ReportedAt)
			cancel()
			if err != nil && o.logger != nil {
				o.logger.Warn("failed to reconcile restart health event", "agent_id", event.AgentID.String(), "error", err)
			}
		}
		select {
		case <-o.runCtx.Done():
			return
		case <-o.notify:
		}
	}
}

func (o *queuedHealthObserver) Stop(ctx context.Context) error {
	o.stopOnce.Do(func() {
		o.mu.Lock()
		o.stopped = true
		o.pending = nil
		o.mu.Unlock()
		o.runCancel()
	})
	select {
	case <-o.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
