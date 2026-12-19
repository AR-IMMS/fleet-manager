package app

import (
	"context"
	"log/slog"
	"sync"
	"time"

	identityport "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	platformnats "github.com/AR-IMMS/fleet-manager/internal/platform/nats"
)

type asyncHardwareObserver struct {
	natsClient *platformnats.Client
	logger     *slog.Logger
	queue      chan identityport.AgentHardwareEvent
	stopOnce   sync.Once
	cancel     context.CancelFunc
	done       chan struct{}
}

func newAsyncHardwareObserver(parent context.Context, natsClient *platformnats.Client, logger *slog.Logger) *asyncHardwareObserver {
	ctx, cancel := context.WithCancel(parent)
	obs := &asyncHardwareObserver{
		natsClient: natsClient,
		logger:     logger,
		queue:      make(chan identityport.AgentHardwareEvent, 256),
		cancel:     cancel,
		done:       make(chan struct{}),
	}
	go obs.run(ctx)
	return obs
}

func (o *asyncHardwareObserver) OnAgentHardwareObserved(_ context.Context, event identityport.AgentHardwareEvent) {
	if o == nil {
		return
	}
	select {
	case o.queue <- event:
	default:
		if o.logger != nil {
			o.logger.Warn("hardware observer queue full; dropping event", "agent_id", event.AgentID.String())
		}
	}
}

func (o *asyncHardwareObserver) run(ctx context.Context) {
	defer close(o.done)
	for {
		select {
		case <-ctx.Done():
			return
		case event := <-o.queue:
			evt, err := platformnats.BuildAgentHardwareEvent(platformnats.AgentHardwareData{
				AgentID:      event.AgentID.String(),
				SerialNumber: event.Description.SerialNumber,
				CPUArch:      event.Description.Architecture,
				PrimaryIP:    event.Description.PrimaryIP,
				IPAddresses:  event.Description.IPAddresses,
				OS:           event.Description.OS,
				OSVersion:    event.Description.OSVersion,
				Vendor:       event.Description.Vendor,
				Hostname:     event.Description.Hostname,
			}, event.ObservedAt)
			if err != nil {
				if o.logger != nil {
					o.logger.Warn("failed to build hardware event", "agent_id", event.AgentID.String(), "error", err)
				}
				continue
			}
			pubCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			if pubErr := o.natsClient.PublishAgentHardware(pubCtx, evt); pubErr != nil && o.logger != nil {
				o.logger.Warn("failed to publish hardware event", "agent_id", event.AgentID.String(), "error", pubErr)
			}
			cancel()
		}
	}
}

func (o *asyncHardwareObserver) Stop(ctx context.Context) error {
	if o == nil {
		return nil
	}
	o.stopOnce.Do(o.cancel)
	select {
	case <-o.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
