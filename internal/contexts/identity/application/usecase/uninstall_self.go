package usecase

import (
	"context"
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
// disconnects live OpAMP sessions, and emits fleet.agent.uninstalled + audit events.
type SelfUninstallAgentUseCase struct {
	Revoke        RevokeAgentUseCase
	NodeLookup    EnrollmentNodeLookup
	OnUninstalled func(ctx context.Context, evt SelfUninstallEvent)
	Audit         func(ctx context.Context, action, resourceType, resourceID, detail string)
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

	if err := u.Revoke.Execute(ctx, port.RevokeAgentCommand{
		AgentID:      agentID,
		EnrollmentID: enrollmentID,
		NodeID:       nodeID,
		Reason:       reason,
	}); err != nil {
		return SelfUninstallResult{}, err
	}

	nowFn := u.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	occurredAt := nowFn().UTC()

	if u.OnUninstalled != nil {
		u.OnUninstalled(ctx, SelfUninstallEvent{
			AgentID:      agentID,
			EnrollmentID: enrollmentID,
			NodeID:       nodeID,
			Reason:       reason,
			AgentVersion: strings.TrimSpace(req.AgentVersion),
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
