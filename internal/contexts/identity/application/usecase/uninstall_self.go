package usecase

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// SelfUninstallRequest captures an authenticated Agent's uninstall notification.
type SelfUninstallRequest struct {
	AgentID      string
	EnrollmentID string
	Reason       string
	AgentVersion string
	Purge        bool
}

// SelfUninstallResult describes the completed revocation outcome.
type SelfUninstallResult struct {
	AgentID      string
	EnrollmentID string
	NodeID       string
	Status       string
}

// SelfUninstallEvent describes the durable event emitted after revocation commits.
type SelfUninstallEvent struct {
	AgentID      string
	EnrollmentID string
	NodeID       string
	Reason       string
	AgentVersion string
	Purge        bool
	OccurredAt   time.Time
}

// EnrollmentNodeLookup resolves the NodeID bound to an enrollment ID.
type EnrollmentNodeLookup interface {
	FindNodeIDByEnrollment(ctx context.Context, enrollmentID string) (string, error)
}

// SelfUninstallAgentUseCase revokes an enrolled Agent initiated by agentctl uninstall,
// disconnects live OpAMP sessions, persists a durable uninstall outbox record in the
// same MongoDB transaction, and publishes fleet.agent.uninstalled + audit events.
type SelfUninstallAgentUseCase struct {
	Revoke        RevokeAgentUseCase
	NodeLookup    EnrollmentNodeLookup
	OutboxStore   port.UninstallEventStore
	Publisher     port.UninstallEventPublisher
	OnUninstalled func(ctx context.Context, evt SelfUninstallEvent)
	Audit         func(ctx context.Context, action, resourceType, resourceID, detail string)
	Logger        *slog.Logger
	Now           func() time.Time
}

// Execute revokes the authenticated Agent's enrollment and notifies downstream consumers.
func (u SelfUninstallAgentUseCase) Execute(ctx context.Context, req SelfUninstallRequest) (SelfUninstallResult, error) {
	if ctx == nil {
		return SelfUninstallResult{}, domain.ErrEnrollmentConflict
	}
	agentID := strings.TrimSpace(req.AgentID)
	enrollmentID := strings.TrimSpace(req.EnrollmentID)
	if agentID == "" || enrollmentID == "" {
		return SelfUninstallResult{}, domain.ErrEnrollmentConflict
	}
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		reason = "AGENT_UNINSTALLED"
	}
	if len(reason) > 128 {
		reason = reason[:128]
	}

	nodeID := ""
	if u.NodeLookup != nil {
		if foundNode, err := u.NodeLookup.FindNodeIDByEnrollment(ctx, enrollmentID); err == nil {
			nodeID = strings.TrimSpace(foundNode)
		}
	}

	nowFn := u.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	occurredAt := nowFn().UTC()
	agentVersion := strings.TrimSpace(req.AgentVersion)

	var outboxInput *port.UninstallOutboxInput
	if u.OutboxStore != nil || u.Publisher != nil {
		outboxInput = &port.UninstallOutboxInput{
			Reason:       reason,
			AgentVersion: agentVersion,
			Purge:        req.Purge,
			OccurredAt:   occurredAt,
		}
	}

	if err := u.Revoke.Execute(ctx, port.RevokeAgentCommand{
		AgentID:         agentID,
		EnrollmentID:    enrollmentID,
		NodeID:          nodeID,
		Reason:          reason,
		UninstallOutbox: outboxInput,
	}); err != nil {
		return SelfUninstallResult{}, err
	}

	if u.Logger != nil {
		u.Logger.InfoContext(ctx, "agent self-uninstall revoked",
			"agent_id", agentID,
			"enrollment_id", enrollmentID,
			"node_id", nodeID,
			"purge", req.Purge,
			"reason", reason,
			"agent_version", agentVersion,
		)
	}

	if u.Publisher != nil {
		rec := port.UninstallEventRecord{
			EnrollmentID: enrollmentID,
			AgentID:      agentID,
			NodeID:       nodeID,
			Reason:       reason,
			AgentVersion: agentVersion,
			Purge:        req.Purge,
			OccurredAt:   occurredAt,
		}
		if err := u.Publisher.PublishAgentUninstalled(ctx, rec); err != nil {
			if u.Logger != nil {
				u.Logger.WarnContext(ctx, "immediate fleet.agent.uninstalled publish failed; outbox sweeper will retry",
					"agent_id", agentID, "enrollment_id", enrollmentID, "error", err)
			}
		} else if u.OutboxStore != nil {
			if markErr := u.OutboxStore.MarkUninstallEventPublished(ctx, enrollmentID, nowFn().UTC()); markErr != nil && u.Logger != nil {
				u.Logger.WarnContext(ctx, "failed to mark uninstall outbox published",
					"agent_id", agentID, "enrollment_id", enrollmentID, "error", markErr)
			}
		}
	} else if u.OnUninstalled != nil {
		u.OnUninstalled(ctx, SelfUninstallEvent{
			AgentID:      agentID,
			EnrollmentID: enrollmentID,
			NodeID:       nodeID,
			Reason:       reason,
			AgentVersion: agentVersion,
			Purge:        req.Purge,
			OccurredAt:   occurredAt,
		})
	}
	if u.Audit != nil {
		u.Audit(ctx, "agent_uninstalled", "agent", agentID, reason)
	}

	return SelfUninstallResult{
		AgentID:      agentID,
		EnrollmentID: enrollmentID,
		NodeID:       nodeID,
		Status:       "revoked",
	}, nil
}
