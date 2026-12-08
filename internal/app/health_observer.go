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
	queue      chan identityport.HealthReportEvent
	stopOnce   sync.Once
	done       chan struct{}
}

func newQueuedHealthObserver(reconciler opsusecase.RestartHealthReconciler, logger *slog.Logger) *queuedHealthObserver {
	o := &queuedHealthObserver{
		reconciler: reconciler,
		logger:     logger,
		queue:      make(chan identityport.HealthReportEvent, 256),
		done:       make(chan struct{}),
	}
	go o.run()
	return o
}

func (o *queuedHealthObserver) OnHealthReported(_ context.Context, event identityport.HealthReportEvent) {
	select {
	case o.queue <- event:
	default:
		if o.logger != nil {
			o.logger.Warn("health observer queue full; dropping intermediate report", "agent_id", event.AgentID.String())
		}
	}
}

func (o *queuedHealthObserver) run() {
	defer close(o.done)
	for event := range o.queue {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := o.reconciler.OnHealthReported(ctx, event.AgentID.String(), event.Healthy, event.StartTimeUnixNano, event.ReportedAt)
		cancel()
		if err != nil && o.logger != nil {
			o.logger.Warn("failed to reconcile restart health event", "agent_id", event.AgentID.String(), "error", err)
		}
	}
}

func (o *queuedHealthObserver) Stop(ctx context.Context) error {
	o.stopOnce.Do(func() {
		close(o.queue)
	})
	select {
	case <-o.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
