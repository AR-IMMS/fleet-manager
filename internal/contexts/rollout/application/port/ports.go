// Package port defines outbound application seams for rollout orchestration.
package port

import (
	"context"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
)

// RevisionComponent identifies one Collector component required by a config revision.
type RevisionComponent struct {
	Kind string
	Type string
}

// RevisionSnapshot contains the immutable revision fields required for delivery.
type RevisionSnapshot struct {
	RevisionID         string
	SHA256             string
	RawYAML            string
	RequiredComponents []RevisionComponent
}

// RevisionReader reads validated immutable revisions from configuration storage.
type RevisionReader interface {
	GetValidatedRevision(ctx context.Context, revisionID string) (RevisionSnapshot, error)
}

// CompatibilityCheck captures live-lease eligibility before pushing remote config.
type CompatibilityCheck struct {
	EnrollmentID string
	Live         bool
	OS           string
	Compatible   bool
	Reason       string
	Missing      []RevisionComponent
}

// AgentDeliveryPort checks live lease compatibility and delivers OpAMP RemoteConfig.
type AgentDeliveryPort interface {
	CheckLiveCompatibility(ctx context.Context, agentID string, required []RevisionComponent) (CompatibilityCheck, error)
	PushRemoteConfig(ctx context.Context, agentID, enrollmentID string, cfgHash []byte, rawYAML []byte) error
}

// AssignmentStore persists single-owner per-Agent configuration assignments.
type AssignmentStore interface {
	GetByAgentID(ctx context.Context, agentID string) (domain.Assignment, error)
	Upsert(ctx context.Context, assignment domain.Assignment) error
}

// AssignCommand instructs AgentReconciler to assign a revision to an Agent.
type AssignCommand struct {
	AgentID        string
	RevisionID     string
	ManagedBy      domain.ManagedBy
	OwnerID        string
	ActorID        string
	IdempotencyKey string
}

// RollbackCommand instructs AgentReconciler to restore the prior or target revision.
type RollbackCommand struct {
	AgentID          string
	TargetRevisionID string
	ActorID          string
	IdempotencyKey   string
}

// ReleaseManualCommand releases MANUAL ownership lock on an Agent assignment.
type ReleaseManualCommand struct {
	AgentID        string
	ActorID        string
	IdempotencyKey string
}

// StatusNotification carries an OpAMP Agent status/effective/health update for reconciliation.
type StatusNotification struct {
	AgentID  string
	Sequence uint64
	Report   domain.StatusReport
}

// ReconcilerDispatcher serializes AgentReconciler commands per agent_id via Restate or Direct lock.
type ReconcilerDispatcher interface {
	Assign(ctx context.Context, cmd AssignCommand) (domain.Assignment, error)
	Rollback(ctx context.Context, cmd RollbackCommand) (domain.Assignment, error)
	ReleaseManual(ctx context.Context, cmd ReleaseManualCommand) (domain.Assignment, error)
	GetAssignment(ctx context.Context, agentID string) (domain.Assignment, error)
	NotifyStatus(ctx context.Context, notification StatusNotification) error
}
