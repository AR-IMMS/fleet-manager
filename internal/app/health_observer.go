package app

import (
	"context"
	"log/slog"
	"time"

	identityport "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	opsusecase "github.com/AR-IMMS/fleet-manager/internal/contexts/operations/application/usecase"
)

type queuedHealthObserver struct {
	queue *boundedEventQueue[identityport.HealthReportEvent]
}

func newQueuedHealthObserver(reconciler opsusecase.RestartHealthReconciler, logger *slog.Logger) *queuedHealthObserver {
	q := newBoundedEventQueue(
		"health_report",
		defaultObserverQueueCapacity,
		defaultObserverWorkers,
		5*time.Second,
		logger,
		func(ctx context.Context, event identityport.HealthReportEvent) {
			if err := reconciler.OnHealthReportedWithVersion(ctx, event.AgentID.String(), event.Healthy, event.StartTimeUnixNano, event.ServiceVersion, event.ReportedAt); err != nil && logger != nil {
				logger.Warn("failed to reconcile restart health event", "agent_id", event.AgentID.String(), "error", err)
			}
		},
	)
	return &queuedHealthObserver{queue: q}
}

func (o *queuedHealthObserver) OnHealthReported(_ context.Context, event identityport.HealthReportEvent) {
	o.queue.Enqueue(event)
}

func (o *queuedHealthObserver) Stop(ctx context.Context) error {
	return o.queue.Stop(ctx)
}
