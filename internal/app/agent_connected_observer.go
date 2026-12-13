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
	mu         sync.Mutex
	pending    []identityport.AgentConnectedEvent
	notify     chan struct{}
	stopped    bool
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
		notify:     make(chan struct{}, 1),
		runCtx:     runCtx,
		runCancel:  runCancel,
		done:       make(chan struct{}),
	}
	go o.run()
	return o
}

func (o *queuedAgentConnectedObserver) OnAgentConnected(_ context.Context, ev identityport.AgentConnectedEvent) {
	o.mu.Lock()
	if o.stopped {
		o.mu.Unlock()
		return
	}
	o.pending = append(o.pending, ev)
	o.mu.Unlock()
	select {
	case o.notify <- struct{}{}:
	default:
	}
}

func (o *queuedAgentConnectedObserver) popNext() (identityport.AgentConnectedEvent, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.pending) == 0 {
		return identityport.AgentConnectedEvent{}, false
	}
	next := o.pending[0]
	o.pending = o.pending[1:]
	if len(o.pending) == 0 {
		o.pending = nil
	}
	return next, true
}

func (o *queuedAgentConnectedObserver) run() {
	defer close(o.done)
	for {
		for {
			if o.runCtx.Err() != nil {
				return
			}
			ev, ok := o.popNext()
			if !ok {
				break
			}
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
		select {
		case <-o.runCtx.Done():
			return
		case <-o.notify:
		}
	}
}

func (o *queuedAgentConnectedObserver) Stop(ctx context.Context) error {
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
