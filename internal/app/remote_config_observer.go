package app

import (
	"context"
	"log/slog"
	"sync"
	"time"

	identityport "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	rolloutport "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	rolloutusecase "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/usecase"
	rolloutdomain "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
)

type queuedRemoteConfigObserver struct {
	dispatcher rolloutport.ReconcilerDispatcher
	drift      rolloutusecase.DriftReconcilerUseCase
	logger     *slog.Logger
	queue      chan identityport.RemoteConfigReport
	stopCh     chan struct{}
	runCtx     context.Context
	runCancel  context.CancelFunc
	stopOnce   sync.Once
	done       chan struct{}
}

func newQueuedRemoteConfigObserver(
	dispatcher rolloutport.ReconcilerDispatcher,
	drift rolloutusecase.DriftReconcilerUseCase,
	logger *slog.Logger,
) *queuedRemoteConfigObserver {
	runCtx, runCancel := context.WithCancel(context.Background())
	o := &queuedRemoteConfigObserver{
		dispatcher: dispatcher,
		drift:      drift,
		logger:     logger,
		queue:      make(chan identityport.RemoteConfigReport, 256),
		stopCh:     make(chan struct{}),
		runCtx:     runCtx,
		runCancel:  runCancel,
		done:       make(chan struct{}),
	}
	go o.run()
	return o
}

func (o *queuedRemoteConfigObserver) OnRemoteConfigReported(_ context.Context, report identityport.RemoteConfigReport) {
	select {
	case <-o.stopCh:
		return
	default:
	}
	select {
	case <-o.stopCh:
		return
	case o.queue <- report:
	default:
		if o.logger != nil {
			o.logger.Warn("remote config observer queue full; dropping intermediate report", "agent_id", report.AgentID.String())
		}
	}
}

func (o *queuedRemoteConfigObserver) run() {
	defer close(o.done)
	for {
		select {
		case <-o.stopCh:
			return
		case report := <-o.queue:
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
			ctx, cancel := context.WithTimeout(o.runCtx, 5*time.Second)
			err := o.dispatcher.NotifyStatus(ctx, notification)
			if err != nil && o.logger != nil {
				o.logger.Warn("failed to notify AgentReconciler of OpAMP status", "agent_id", report.AgentID.String(), "error", err)
			}
			if _, dErr := o.drift.OnStatusObserved(ctx, notification); dErr != nil && o.logger != nil {
				o.logger.Warn("failed event-driven Policy drift reconcile", "agent_id", report.AgentID.String(), "error", dErr)
			}
			cancel()
		}
	}
}

func (o *queuedRemoteConfigObserver) Stop(ctx context.Context) error {
	o.stopOnce.Do(func() {
		close(o.stopCh)
		o.runCancel()
	})
	select {
	case <-o.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
