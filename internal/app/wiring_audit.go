package app

import (
	"context"
	"log/slog"

	platformnats "github.com/AR-IMMS/fleet-manager/internal/platform/nats"
)

func auditEmitFunc(natsClient *platformnats.Client, logger *slog.Logger) func(context.Context, string, string, string, map[string]string) {
	if natsClient == nil {
		return nil
	}
	return func(ctx context.Context, action, resourceType, resourceID string, details map[string]string) {
		if err := natsClient.PublishAudit(ctx, platformnats.AuditEvent{
			Action:       action,
			ResourceType: resourceType,
			ResourceID:   resourceID,
			Details:      details,
		}); err != nil && logger != nil {
			logger.Warn("failed to publish fleet audit event", "action", action, "resource_id", resourceID, "error", err)
		}
	}
}
