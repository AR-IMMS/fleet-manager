package app

import (
	"context"
	"log/slog"
	"sync"
	"time"

	identityport "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	rolloutport "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	rolloutusecase "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/usecase"
)

type queuedAgentConnectedObserver struct {
	dispatcher rolloutport.ReconcilerDispatcher
	drift      rolloutusecase.DriftReconcilerUseCase
	logger     *slog.Logger
	queue      chan identityport.AgentConnectedEvent
	stopCh     chan struct{}
	runCtx     context.Context
	runCancel  context.CancelFunc
	stopOnce   sync.Once
	done       chan struct{}
}

func newQueuedAgentConnectedObserver(
	dispatcher rolloutport.ReconcilerDispatcher,
	drift rolloutusecase.DriftReconcilerUseCase,
	logger *slog.Logger,
) *queuedAgentConnectedObserver {
	runCtx, runCancel := context.WithCancel(context.Background())
	o := &queuedAgentConnectedObserver{
		dispatcher: dispatcher,
		drift:      drift,
		logger:     logger,
		queue:      make(chan identityport.AgentConnectedEvent, 256),
		stopCh:     make(chan struct{}),
		runCtx:     runCtx,
		runCancel:  runCancel,
		done:       make(chan struct{}),
	}
	go o.run()
	return o
}

func (o *queuedAgentConnectedObserver) OnAgentConnected(_ context.Context, ev identityport.AgentConnectedEvent) {
	select {
	case <-o.stopCh:
		return
	default:
	}
	select {
	case <-o.stopCh:
		return
	case o.queue <- ev:
	default:
		if o.logger != nil {
			o.logger.Warn("agent connected observer queue full; dropping intermediate event", "agent_id", ev.AgentID.String())
		}
	}
}

func (o *queuedAgentConnectedObserver) run() {
	defer close(o.done)
	for {
		select {
		case <-o.stopCh:
			return
		case ev := <-o.queue:
			ctx, cancel := context.WithTimeout(o.runCtx, 10*time.Second)
			err := o.dispatcher.NotifyAgentConnected(ctx, rolloutport.AgentConnectedNotification{
				AgentID:            ev.AgentID.String(),
				EnrollmentID:       ev.EnrollmentID,
				Sequence:           ev.Sequence,
				ComponentsComplete: ev.ComponentsComplete,
				ConnectedAt:        ev.ConnectedAt,
			})
			if err != nil && o.logger != nil {
				o.logger.Warn("failed to notify AgentReconciler of Agent connection", "agent_id", ev.AgentID.String(), "error", err)
			}
			if dErr := o.drift.OnAgentConnected(ctx, ev.AgentID.String()); dErr != nil && o.logger != nil {
				o.logger.Warn("failed to evaluate Policy/Drift on Agent connection", "agent_id", ev.AgentID.String(), "error", dErr)
			}
			cancel()
		}
	}
}

func (o *queuedAgentConnectedObserver) Stop(ctx context.Context) error {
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

type enrolledPolicyBridge struct {
	mu     sync.RWMutex
	logger *slog.Logger
	drift  *rolloutusecase.DriftReconcilerUseCase
}

func newEnrolledPolicyBridge(logger *slog.Logger) *enrolledPolicyBridge {
	return &enrolledPolicyBridge{logger: logger}
}

func (b *enrolledPolicyBridge) Bind(drift rolloutusecase.DriftReconcilerUseCase) {
	b.mu.Lock()
	b.drift = &drift
	b.mu.Unlock()
}

func (b *enrolledPolicyBridge) OnAgentEnrolled(ctx context.Context, ev identityport.AgentEnrolledEvent) {
	b.mu.RLock()
	drift := b.drift
	b.mu.RUnlock()
	if drift == nil {
		return
	}
	if err := drift.OnAgentConnected(ctx, ev.AgentID.String()); err != nil && b.logger != nil {
		b.logger.Warn("failed to evaluate Policy on enrollment", "agent_id", ev.AgentID.String(), "error", err)
	}
}
