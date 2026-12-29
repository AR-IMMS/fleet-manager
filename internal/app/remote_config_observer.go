package app

import (
	"context"
	"log/slog"
	"time"

	identityport "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	rolloutport "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	rolloutusecase "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/usecase"
	rolloutdomain "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
)

type queuedRemoteConfigObserver struct {
	queue *boundedEventQueue[identityport.RemoteConfigReport]
}

func newQueuedRemoteConfigObserver(
	dispatcher rolloutport.ReconcilerDispatcher,
	drift rolloutusecase.DriftReconcilerUseCase,
	logger *slog.Logger,
	onStatusProcessed ...func(),
) *queuedRemoteConfigObserver {
	var afterStatus func()
	if len(onStatusProcessed) > 0 {
		afterStatus = onStatusProcessed[0]
	}
	q := newBoundedEventQueue(
		"remote_config",
		defaultObserverQueueCapacity,
		defaultObserverWorkers,
		5*time.Second,
		logger,
		func(ctx context.Context, report identityport.RemoteConfigReport) {
			notification := rolloutport.StatusNotification{
				AgentID:  report.AgentID.String(),
				Sequence: report.Sequence,
				Report: rolloutdomain.StatusReport{
					EnrollmentID:           report.EnrollmentID,
					HasRemoteConfigStatus:  report.HasRemoteConfigStatus,
					ReportedHashHex:        report.ReportedHashHex,
					Status:                 report.Status,
					ErrorMessage:           report.ErrorMessage,
					EffectiveConfigPresent: report.EffectiveConfigPresent,
					EffectiveConfigHashHex: report.EffectiveConfigHashHex,
					CurrentHealthy:         report.CurrentHealthy,
					ReportedAt:             report.ReportedAt,
				},
			}
			if err := dispatcher.NotifyStatus(ctx, notification); err != nil && logger != nil {
				logger.Warn("failed to notify AgentReconciler of OpAMP status", "agent_id", report.AgentID.String(), "error", err)
			}
			if _, dErr := drift.OnStatusObserved(ctx, notification); dErr != nil && logger != nil {
				logger.Warn("failed event-driven Policy drift reconcile", "agent_id", report.AgentID.String(), "error", dErr)
			}
			if afterStatus != nil {
				afterStatus()
			}
		},
	)
	return &queuedRemoteConfigObserver{queue: q}
}

func (o *queuedRemoteConfigObserver) OnRemoteConfigReported(_ context.Context, report identityport.RemoteConfigReport) {
	o.queue.Enqueue(report)
}

func (o *queuedRemoteConfigObserver) Stop(ctx context.Context) error {
	return o.queue.Stop(ctx)
}
