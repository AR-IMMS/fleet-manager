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
	ConfigID           string
	RevisionID         string
	Version            uint32
	SHA256             string
	RawYAML            string
	RequiredComponents []RevisionComponent
	ReferencedEnvVars  []string
}

// RevisionReader reads validated immutable revisions from configuration storage.
type RevisionReader interface {
	GetValidatedRevision(ctx context.Context, revisionID string) (RevisionSnapshot, error)
}

// CompatibilityCheck captures Agent runtime eligibility before pushing remote config.
type CompatibilityCheck struct {
	EnrollmentID           string
	Live                   bool
	OS                     string
	Compatible             bool
	Reason                 string
	Missing                []RevisionComponent
	ConfiguredEnvKeys      []string
	MissingEnvVars         []string
	LiveReportedHashHex    string
	LiveEffectiveHashHex   string
	LiveRemoteConfigStatus string
	LiveHealthy            bool
}

// AgentDeliveryPort checks Agent runtime compatibility and delivers OpAMP RemoteConfig.
type AgentDeliveryPort interface {
	CheckLiveCompatibility(ctx context.Context, agentID string, required []RevisionComponent) (CompatibilityCheck, error)
	PushRemoteConfig(ctx context.Context, agentID, enrollmentID string, cfgHash []byte, rawYAML []byte) error
}

// AssignmentStore persists single-owner per-Agent configuration assignments.
type AssignmentStore interface {
	GetByAgentID(ctx context.Context, agentID string) (domain.Assignment, error)
	Upsert(ctx context.Context, assignment domain.Assignment) error
	ListPolicyManaged(ctx context.Context) ([]domain.Assignment, error)
	ListPending(ctx context.Context) ([]domain.Assignment, error)
	FindByAgentIDs(ctx context.Context, agentIDs []string) (map[string]domain.Assignment, error)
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
// completed its AvailableComponents inventory.
type AgentConnectedNotification struct {
	AgentID            string
	EnrollmentID       string
	Sequence           uint64
	ComponentsComplete bool
	ConnectedAt        time.Time
}

// ReconcilerDispatcher serializes AgentReconciler commands per agent_id.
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
	OnlyIfCurrentState domain.TargetState
}

// DeploymentListQuery controls descending cursor-paginated listing of bulk deployments.
type DeploymentListQuery struct {
	Cursor     string
	Limit      int
	Status     domain.DeploymentStatus
	ConfigID   string
	RevisionID string
}

// DeploymentPage holds one page of Deployment items and an opaque next cursor.
type DeploymentPage struct {
	Items      []domain.Deployment
	NextCursor string
}

// DeploymentStore persists immutable target snapshot deployments and per-target dispatch transitions.
type DeploymentStore interface {
	CreateOrGetByIdempotencyKey(ctx context.Context, dep domain.Deployment) (stored domain.Deployment, deduplicated bool, err error)
	GetByID(ctx context.Context, deploymentID string) (domain.Deployment, error)
	List(ctx context.Context, query DeploymentListQuery) (DeploymentPage, error)
	UpdateTarget(ctx context.Context, deploymentID, agentID string, update DeploymentTargetUpdate) (domain.Deployment, bool, error)
}

// DeploymentTargetListQuery controls ascending cursor-paginated listing of targets in one Deployment.
type DeploymentTargetListQuery struct {
	DeploymentID    string
	Cursor          string
	Limit           int
	HasWaveIndex    bool
	WaveIndex       int
	State           domain.TargetState
	AssignmentState domain.AssignmentState
}

// DeploymentTargetPage holds one page of DeploymentTarget items and an opaque next cursor.
type DeploymentTargetPage struct {
	Items      []domain.DeploymentTarget
	NextCursor string
}

// DeploymentLifecycleStore supports atomic cancel/resume transitions and paginated target reads.
type DeploymentLifecycleStore interface {
	CancelDeployment(ctx context.Context, deploymentID string, updatedAt time.Time) (domain.Deployment, error)
	ResumeDeployment(ctx context.Context, deploymentID string, updatedAt time.Time) (domain.Deployment, error)
	ListTargets(ctx context.Context, query DeploymentTargetListQuery) (DeploymentTargetPage, error)
}

// StagedDeploymentStore optionally supports scheduled and multi-wave progression queries.
type StagedDeploymentStore interface {
	ListActiveStaged(ctx context.Context) ([]domain.Deployment, error)
	UpdateDeploymentProgress(ctx context.Context, deploymentID string, status domain.DeploymentStatus, currentWave int, pausedReason string, updatedAt time.Time) error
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

// DeploymentDispatcher starts async bulk rollout fan-out.
type DeploymentDispatcher interface {
	StartDeployment(ctx context.Context, cmd RunDeploymentCommand) error
}

// LiveAgent describes an active Agent's selector attributes, online state, and observed config hashes.
type LiveAgent struct {
	AgentID                string
	EnrollmentID           string
	Online                 bool
	OS                     string
	Arch                   string
	Env                    string
	Hostname               string
	HostTags               map[string]string
	ComponentsComplete     bool
	EffectiveConfigHashHex string
	ReportedConfigHashHex  string
}

// Labels returns selector matching attributes for Policy evaluation.
func (a LiveAgent) Labels() domain.AgentLabels {
	return domain.AgentLabels{
		AgentID:  a.AgentID,
		OS:       a.OS,
		Arch:     a.Arch,
		Env:      a.Env,
		Hostname: a.Hostname,
		HostTags: a.HostTags,
	}
}

// AgentDirectoryPort lists active Agents (online and offline) from persisted identity state.
type AgentDirectoryPort interface {
	ListAgents() []LiveAgent
	GetAgent(agentID string) (LiveAgent, bool)
}

// BatchAgentDirectoryPort optionally resolves a batch of active Agents in one round-trip.
type BatchAgentDirectoryPort interface {
	GetAgentsByIDs(ctx context.Context, agentIDs []string) map[string]LiveAgent
}

// PolicyListQuery controls descending cursor-paginated listing of Policies.
type PolicyListQuery struct {
	Cursor     string
	Limit      int
	HasEnabled bool
	Enabled    bool
}

// PolicyPage holds one page of Policy records and an opaque next cursor.
type PolicyPage struct {
	Items      []domain.Policy
	NextCursor string
}

// PolicyStore persists Policy entities in fleet_policies.
type PolicyStore interface {
	Create(ctx context.Context, policy domain.Policy) error
	GetByID(ctx context.Context, policyID string) (domain.Policy, error)
	List(ctx context.Context, query PolicyListQuery) (PolicyPage, error)
	ListEnabled(ctx context.Context) ([]domain.Policy, error)
	Update(ctx context.Context, policy domain.Policy) error
	Delete(ctx context.Context, policyID string) error
}
