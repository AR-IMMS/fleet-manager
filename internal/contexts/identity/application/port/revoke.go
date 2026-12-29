package port

import (
	"context"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// UninstallOutboxInput requests durable persistence of a fleet.agent.uninstalled
// outbox event inside the same MongoDB transaction as revocation.
type UninstallOutboxInput struct {
	Reason       string
	AgentVersion string
	Purge        bool
	OccurredAt   time.Time
}

// RevokeAgentCommand revokes an exact enrolled agent generation and its credentials
// and/or cancels any pending invitations for a Node.
// AgentID and EnrollmentID may both be empty when NodeID only has PENDING invitations.
type RevokeAgentCommand struct {
	AgentID         string
	EnrollmentID    string
	NodeID          string
	Reason          string
	UninstallOutbox *UninstallOutboxInput
}

// RevokeAgentStore commits enrollment/credential revocation and pending invitation
// cancellation atomically in MongoDB.
type RevokeAgentStore interface {
	RevokeAgent(ctx context.Context, cmd RevokeAgentCommand) error
}

// RevokeAgentExecutor validates and executes agent revocation and session termination.
type RevokeAgentExecutor interface {
	Execute(ctx context.Context, cmd RevokeAgentCommand) error
}

// EnrollmentSessionInvalidator fences live OpAMP sessions after durable revocation.
type EnrollmentSessionInvalidator interface {
	InvalidateEnrollment(ctx context.Context, agentID domain.AgentID, enrollmentID string) error
}
