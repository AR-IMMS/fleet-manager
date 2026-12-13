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
	mu         sync.Mutex
	pending    []identityport.RemoteConfigReport
	notify     chan struct{}
	stopped    bool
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
		notify:     make(chan struct{}, 1),
		runCtx:     runCtx,
		runCancel:  runCancel,
		done:       make(chan struct{}),
	}
	go o.run()
	return o
}

func (o *queuedRemoteConfigObserver) OnRemoteConfigReported(_ context.Context, report identityport.RemoteConfigReport) {
	o.mu.Lock()
	if o.stopped {
		o.mu.Unlock()
		return
	}
	o.pending = append(o.pending, report)
	o.mu.Unlock()
	select {
	case o.notify <- struct{}{}:
	default:
	}
}

func (o *queuedRemoteConfigObserver) popNext() (identityport.RemoteConfigReport, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.pending) == 0 {
		return identityport.RemoteConfigReport{}, false
	}
	next := o.pending[0]
	o.pending = o.pending[1:]
	if len(o.pending) == 0 {
		o.pending = nil
	}
	return next, true
}

func (o *queuedRemoteConfigObserver) run() {
	defer close(o.done)
	for {
		for {
			if o.runCtx.Err() != nil {
				return
			}
			report, ok := o.popNext()
			if !ok {
				break
			}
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
		select {
		case <-o.runCtx.Done():
			return
		case <-o.notify:
		}
	}
}

func (o *queuedRemoteConfigObserver) Stop(ctx context.Context) error {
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
