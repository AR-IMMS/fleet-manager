// Package port defines outbound application seams for rollout orchestration.
package port

import (
	"context"
	"time"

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
	ForceOverride  bool
	DeferIfOffline bool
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

// AgentConnectedNotification notifies AgentReconciler that an Agent came online or
// completed its AvailableComponents inventory so deferred PENDING_OFFLINE deployments can resume.
type AgentConnectedNotification struct {
	AgentID            string
	EnrollmentID       string
	Sequence           uint64
	ComponentsComplete bool
	ConnectedAt        time.Time
}

// ReconcilerDispatcher serializes AgentReconciler commands per agent_id via Restate or Direct lock.
type ReconcilerDispatcher interface {
	Assign(ctx context.Context, cmd AssignCommand) (domain.Assignment, error)
	Rollback(ctx context.Context, cmd RollbackCommand) (domain.Assignment, error)
	ReleaseManual(ctx context.Context, cmd ReleaseManualCommand) (domain.Assignment, error)
	GetAssignment(ctx context.Context, agentID string) (domain.Assignment, error)
	NotifyStatus(ctx context.Context, notification StatusNotification) error
	NotifyAgentConnected(ctx context.Context, notification AgentConnectedNotification) error
}

// DeploymentTargetUpdate describes a conditional or unconditional transition of one target inside a Deployment.
type DeploymentTargetUpdate struct {
	State              domain.TargetState
	ManagedBy          domain.ManagedBy
	SkipReason         string
	PreviousRevisionID string
	LastError          string
	UpdatedAt          time.Time
	OnlyIfRevisionHash string
	OnlyIfCurrentState domain.TargetState
}

// DeploymentListQuery controls descending cursor-paginated listing of bulk deployments.
type DeploymentListQuery struct {
	Cursor string
	Limit  int
	Status domain.DeploymentStatus
}

// DeploymentPage holds one page of Deployment items and an opaque next cursor.
type DeploymentPage struct {
	Items      []domain.Deployment
	NextCursor string
}

// DeploymentStore persists immutable target snapshot deployments and per-target state transitions.
type DeploymentStore interface {
	CreateOrGetByIdempotencyKey(ctx context.Context, dep domain.Deployment) (stored domain.Deployment, deduplicated bool, err error)
	GetByID(ctx context.Context, deploymentID string) (domain.Deployment, error)
	List(ctx context.Context, query DeploymentListQuery) (DeploymentPage, error)
	UpdateTarget(ctx context.Context, deploymentID, agentID string, update DeploymentTargetUpdate) (domain.Deployment, bool, error)
	FindPendingOfflineByAgentID(ctx context.Context, agentID string) ([]domain.Deployment, error)
}

// RunDeploymentCommand triggers bounded concurrent fan-out of a persisted Deployment.
type RunDeploymentCommand struct {
	DeploymentID   string   `json:"deployment_id"`
	RevisionID     string   `json:"revision_id"`
	TargetAgentIDs []string `json:"target_agent_ids"`
	ForceOverride  bool     `json:"force_override"`
	ActorID        string   `json:"actor_id"`
	MaxConcurrency int      `json:"max_concurrency"`
}

// DeploymentDispatcher starts async bulk rollout fan-out via Restate Workflow or bounded direct pool.
type DeploymentDispatcher interface {
	StartDeployment(ctx context.Context, cmd RunDeploymentCommand) error
}
