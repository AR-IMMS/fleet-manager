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
	queue *boundedEventQueue[identityport.AgentConnectedEvent]
}

func newQueuedAgentConnectedObserver(
	dispatcher rolloutport.ReconcilerDispatcher,
	drift rolloutusecase.DriftReconcilerUseCase,
	logger *slog.Logger,
) *queuedAgentConnectedObserver {
	q := newBoundedEventQueue(
		"agent_connected",
		defaultObserverQueueCapacity,
		defaultObserverWorkers,
		10*time.Second,
		logger,
		func(ctx context.Context, ev identityport.AgentConnectedEvent) {
			err := dispatcher.NotifyAgentConnected(ctx, rolloutport.AgentConnectedNotification{
				AgentID:            ev.AgentID.String(),
				EnrollmentID:       ev.EnrollmentID,
				Sequence:           ev.Sequence,
				ComponentsComplete: ev.ComponentsComplete,
				ConnectedAt:        ev.ConnectedAt,
			})
			if err != nil && logger != nil {
				logger.Warn("failed to notify AgentReconciler of Agent connection", "agent_id", ev.AgentID.String(), "error", err)
			}
			if dErr := drift.OnAgentConnected(ctx, ev.AgentID.String()); dErr != nil && logger != nil {
				logger.Warn("failed to evaluate Policy/Drift on Agent connection", "agent_id", ev.AgentID.String(), "error", dErr)
			}
		},
	)
	return &queuedAgentConnectedObserver{queue: q}
}

func (o *queuedAgentConnectedObserver) OnAgentConnected(_ context.Context, ev identityport.AgentConnectedEvent) {
	o.queue.Enqueue(ev)
}

func (o *queuedAgentConnectedObserver) Stop(ctx context.Context) error {
	return o.queue.Stop(ctx)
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
