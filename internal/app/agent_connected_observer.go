package app

import (
	"context"
	"log/slog"
	"sync"
	"time"

	identityport "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	rolloutport "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
)

type queuedAgentConnectedObserver struct {
	dispatcher rolloutport.ReconcilerDispatcher
	logger     *slog.Logger
	queue      chan identityport.AgentConnectedEvent
	stopOnce   sync.Once
	done       chan struct{}
}

func newQueuedAgentConnectedObserver(dispatcher rolloutport.ReconcilerDispatcher, logger *slog.Logger) *queuedAgentConnectedObserver {
	o := &queuedAgentConnectedObserver{
		dispatcher: dispatcher,
		logger:     logger,
		queue:      make(chan identityport.AgentConnectedEvent, 256),
		done:       make(chan struct{}),
	}
	go o.run()
	return o
}

func (o *queuedAgentConnectedObserver) OnAgentConnected(_ context.Context, ev identityport.AgentConnectedEvent) {
	select {
	case o.queue <- ev:
	default:
		if o.logger != nil {
			o.logger.Warn("agent connected observer queue full; dropping intermediate event", "agent_id", ev.AgentID.String())
		}
	}
}

func (o *queuedAgentConnectedObserver) run() {
	defer close(o.done)
	for ev := range o.queue {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := o.dispatcher.NotifyAgentConnected(ctx, rolloutport.AgentConnectedNotification{
			AgentID:            ev.AgentID.String(),
			EnrollmentID:       ev.EnrollmentID,
			Sequence:           ev.Sequence,
			ComponentsComplete: ev.ComponentsComplete,
			ConnectedAt:        ev.ConnectedAt,
		})
		cancel()
		if err != nil && o.logger != nil {
			o.logger.Warn("failed to notify AgentReconciler of Agent connection", "agent_id", ev.AgentID.String(), "error", err)
		}
	}
}

func (o *queuedAgentConnectedObserver) Stop(ctx context.Context) error {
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
