package app

import (
	"context"
	"log/slog"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/session"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	rolloutdomain "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
	platformnats "github.com/AR-IMMS/fleet-manager/internal/platform/nats"
)

const realtimePublishTimeout = 3 * time.Second

func connectivityChangedEmitFunc(natsClient *platformnats.Client, logger *slog.Logger) func(session.ConnectivityChangeEvent) {
	if natsClient == nil {
		return nil
	}
	return func(evt session.ConnectivityChangeEvent) {
		event, err := platformnats.BuildAgentConnectivityChangedEvent(
			evt.AgentID.String(),
			evt.EnrollmentID,
			string(evt.Connectivity),
			evt.LastSeenAt,
			evt.OccurredAt,
		)
		if err != nil {
			if logger != nil {
				logger.Warn("build connectivity changed event failed", "agent_id", evt.AgentID.String(), "error", err)
			}
			return
		}
		// Never block OpAMP socket goroutines on NATS I/O.
		go func() {
			pubCtx, cancel := context.WithTimeout(context.Background(), realtimePublishTimeout)
			defer cancel()
			if pubErr := natsClient.PublishAgentConnectivityChanged(pubCtx, event); pubErr != nil && logger != nil {
				logger.Warn("publish agent connectivity changed event failed", "agent_id", event.AgentID, "connectivity", event.Data.Connectivity, "error", pubErr)
			}
		}()
	}
}

func invitationChangedEmitFunc(natsClient *platformnats.Client, logger *slog.Logger) func(context.Context, domain.InvitationChangedEvent) {
	if natsClient == nil {
		return nil
	}
	return func(ctx context.Context, evt domain.InvitationChangedEvent) {
		event, err := platformnats.BuildInvitationChangedEvent(
			evt.InvitationID,
			evt.NodeID,
			string(evt.Status),
			evt.OccurredAt,
		)
		if err != nil {
			if logger != nil {
				logger.Warn("build invitation changed event failed", "invitation_id", evt.InvitationID, "error", err)
			}
			return
		}
		pubCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), realtimePublishTimeout)
		defer cancel()
		if pubErr := natsClient.PublishInvitationChanged(pubCtx, event); pubErr != nil && logger != nil {
			logger.Warn("publish invitation changed event failed", "invitation_id", event.InvitationID, "status", event.Data.Status, "error", pubErr)
		}
	}
}

func assignmentUpdatedEmitFunc(natsClient *platformnats.Client, logger *slog.Logger) func(context.Context, rolloutdomain.Assignment) {
	if natsClient == nil {
		return nil
	}
	return func(ctx context.Context, a rolloutdomain.Assignment) {
		state := a.State
		if state == "" {
			state = a.DeriveState()
		}
		event, err := platformnats.BuildAgentAssignmentUpdatedEvent(
			a.AgentID,
			a.DesiredRevisionID,
			string(state),
			string(a.ManagedBy),
			a.LastError,
			a.Version,
			a.UpdatedAt,
		)
		if err != nil {
			if logger != nil {
				logger.Warn("build assignment updated event failed", "agent_id", a.AgentID, "error", err)
			}
			return
		}
		pubCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), realtimePublishTimeout)
		defer cancel()
		if pubErr := natsClient.PublishAgentAssignmentUpdated(pubCtx, event); pubErr != nil && logger != nil {
			logger.Warn("publish assignment updated event failed", "agent_id", event.AgentID, "state", event.Data.State, "error", pubErr)
		}
	}
}
