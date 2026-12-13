package domain

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/shared/brancherr"
)

// DeploymentStatus summarizes the aggregate convergence state of a bulk rollout.
type DeploymentStatus string

const (
	DeploymentStatusInProgress            DeploymentStatus = "IN_PROGRESS"
	DeploymentStatusCompleted             DeploymentStatus = "COMPLETED"
	DeploymentStatusCompletedWithFailures DeploymentStatus = "COMPLETED_WITH_FAILURES"
)

// TargetState tracks the per-agent dispatch lifecycle state inside a bulk Deployment.
type TargetState string

const (
	TargetStateQueued     TargetState = "QUEUED"
	TargetStateDispatched TargetState = "DISPATCHED"
	TargetStateSkipped    TargetState = "SKIPPED"
)

const (
	SkipReasonOwnedByManual            = "OWNED_BY_MANUAL"
	SkipReasonAgentNotFoundOrRevoked   = "AGENT_NOT_FOUND_OR_REVOKED"
	SkipReasonIncompatibleRuntime      = "INCOMPATIBLE_RUNTIME"

	MaxDeploymentTargets         = 1000
	MaxIdempotencyKeyLength      = 128
	DefaultDeploymentListLimit   = 20
	MaxDeploymentListLimit       = 100
	DefaultBulkFanOutConcurrency = 8
)

var (
	ErrDeploymentNotFound         = errors.New("deployment not found")
	ErrDeploymentTargetNotFound   = errors.New("deployment target not found")
	ErrIdempotencyConflict        = errors.New("idempotency key already used with a different request payload")
	ErrDeploymentOwnershipChanged = errors.New("agent assignment is no longer owned by this deployment")
)

// ErrCanaryAndRingRollout rejects canary percentage or ring rollout strategies in v0.1.
func ErrCanaryAndRingRollout() error {
	// BRANCH[G04-P01-CanaryAndRingRollout]
	return brancherr.NewDeferred(
		"CANARY_ROLLOUT_DEFERRED",
		"BRANCH[G04-P01-CanaryAndRingRollout]",
		"canary and ring rollout strategies are deferred in v0.1; all targets roll out concurrently",
	)
}

// ErrDynamicQueryTargetResolution rejects dynamic tag-query targets at deployment creation.
func ErrDynamicQueryTargetResolution() error {
	// BRANCH[G04-P01-DynamicQueryTargetResolution]
	return brancherr.NewDeferred(
		"DYNAMIC_TARGET_QUERY_DEFERRED",
		"BRANCH[G04-P01-DynamicQueryTargetResolution]",
		"dynamic query target resolution is deferred in v0.1; provide explicit target_agent_ids",
	)
}

// ErrMaintenanceWindowScheduling rejects future scheduled maintenance windows.
func ErrMaintenanceWindowScheduling() error {
	// BRANCH[G04-P02-MaintenanceWindowScheduling]
	return brancherr.NewDeferred(
		"MAINTENANCE_WINDOW_DEFERRED",
		"BRANCH[G04-P02-MaintenanceWindowScheduling]",
		"scheduled maintenance window execution is deferred in v0.1; deployments run immediately",
	)
}

// ErrDistributedAtomicRollback rejects multi-agent atomic transactional rollback.
func ErrDistributedAtomicRollback() error {
	// BRANCH[G04-P02-DistributedAtomicRollback]
	return brancherr.NewDeferred(
		"DISTRIBUTED_ATOMIC_ROLLBACK_DEFERRED",
		"BRANCH[G04-P02-DistributedAtomicRollback]",
		"distributed atomic multi-agent rollback is deferred in v0.1; roll back individual targets instead",
	)
}

// DeploymentTarget captures the frozen dispatch state and dynamic convergence join for one Agent.
type DeploymentTarget struct {
	AgentID            string
	ManagedBy          ManagedBy
	State              TargetState
	AssignmentState    AssignmentState
	SkipReason         string
	PreviousRevisionID string
	LastError          string
	UpdatedAt          time.Time
}

// DeploymentSummary aggregates dispatch and joined assignment-convergence counts across targets.
type DeploymentSummary struct {
	Total      int
	Queued     int
	Dispatched int
	Skipped    int
	Pending    int
	Converged  int
	Error      int
}

// Deployment represents an immutable target snapshot bulk rollout operation.
type Deployment struct {
	DeploymentID   string
	IdempotencyKey string
	RequestHash    string
	RevisionID     string
	RevisionHash   string
	ForceOverride  bool
	Status         DeploymentStatus
	Summary        DeploymentSummary
	Targets        []DeploymentTarget
	CreatedBy      string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// Clone returns a deep copy of Deployment.
func (d Deployment) Clone() Deployment {
	d.Targets = slices.Clone(d.Targets)
	return d
}

// NewDeploymentID generates a canonical lowercase UUIDv4 string for a deployment.
func NewDeploymentID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate deployment ID: %w", err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// ValidateIdempotencyKey enforces a non-empty bounded printable ASCII idempotency key.
func ValidateIdempotencyKey(key string) error {
	trimmed := strings.TrimSpace(key)
	if trimmed == "" || len(trimmed) > MaxIdempotencyKeyLength || trimmed != key {
		return fmt.Errorf("%w: idempotency_key is required and must be trimmed ASCII <= %d chars", ErrInvalidRequest, MaxIdempotencyKeyLength)
	}
	for _, r := range key {
		if r < 0x20 || r > 0x7e {
			return fmt.Errorf("%w: idempotency_key must contain printable ASCII", ErrInvalidRequest)
		}
	}
	return nil
}

// NormalizeTargetAgentIDs validates, deduplicates (preserving first-seen order),
// and enforces 1..MaxDeploymentTargets bounds.
func NormalizeTargetAgentIDs(ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, fmt.Errorf("%w: target_agent_ids must contain at least one agent_id", ErrInvalidRequest)
	}
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if !IsValidUUID(id) {
			return nil, fmt.Errorf("%w: invalid target agent_id %q", ErrInvalidRequest, raw)
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	if len(out) > MaxDeploymentTargets {
		return nil, fmt.Errorf("%w: target_agent_ids exceeds limit of %d", ErrInvalidRequest, MaxDeploymentTargets)
	}
	return out, nil
}

// ComputeDeploymentRequestHash hashes canonical sorted target IDs, revision ID, and force_override.
func ComputeDeploymentRequestHash(revisionID string, targetIDs []string, forceOverride bool) string {
	sorted := slices.Clone(targetIDs)
	slices.Sort(sorted)
	var b strings.Builder
	b.WriteString(revisionID)
	b.WriteByte('|')
	if forceOverride {
		b.WriteString("force=1|")
	} else {
		b.WriteString("force=0|")
	}
	b.WriteString(strings.Join(sorted, ","))
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

// ComputeDeploymentSummary aggregates dispatch + joined assignment states and derives DeploymentStatus.
func ComputeDeploymentSummary(targets []DeploymentTarget) (DeploymentSummary, DeploymentStatus) {
	summary := DeploymentSummary{Total: len(targets)}
	for _, t := range targets {
		switch t.State {
		case TargetStateQueued:
			summary.Queued++
		case TargetStateDispatched:
			summary.Dispatched++
			switch t.AssignmentState {
			case AssignmentStateConverged:
				summary.Converged++
			case AssignmentStateError:
				summary.Error++
			default:
				summary.Pending++
			}
		case TargetStateSkipped:
			summary.Skipped++
		}
	}
	switch {
	case summary.Queued > 0 || summary.Pending > 0:
		return summary, DeploymentStatusInProgress
	case summary.Error > 0:
		return summary, DeploymentStatusCompletedWithFailures
	default:
		return summary, DeploymentStatusCompleted
	}
}

// EnrichDeploymentWithAssignments dynamically joins DISPATCHED targets with active Assignment states.
func EnrichDeploymentWithAssignments(dep *Deployment, assignments map[string]Assignment) {
	if dep == nil {
		return
	}
	for i := range dep.Targets {
		if dep.Targets[i].State != TargetStateDispatched {
			continue
		}
		if a, ok := assignments[dep.Targets[i].AgentID]; ok {
			dep.Targets[i].AssignmentState = a.DeriveState()
			if a.LastError != "" {
				dep.Targets[i].LastError = a.LastError
			}
		} else {
			dep.Targets[i].AssignmentState = AssignmentStatePending
		}
	}
	dep.Summary, dep.Status = ComputeDeploymentSummary(dep.Targets)
}

// NewDeployment constructs an immutable-target-snapshot Deployment initialized with QUEUED targets.
func NewDeployment(
	deploymentID, idempotencyKey string,
	rev RevisionTarget,
	targetAgentIDs []string,
	forceOverride bool,
	actorID string,
	now time.Time,
) (Deployment, error) {
	if !IsValidUUID(deploymentID) {
		return Deployment{}, fmt.Errorf("%w: deployment_id must be a canonical lowercase UUID", ErrInvalidRequest)
	}
	if err := ValidateIdempotencyKey(idempotencyKey); err != nil {
		return Deployment{}, err
	}
	if !IsValidUUID(rev.RevisionID) || !IsValidSHA256Hex(rev.SHA256) {
		return Deployment{}, fmt.Errorf("%w: invalid revision target", ErrInvalidRequest)
	}
	if err := ValidateActorID(actorID); err != nil {
		return Deployment{}, err
	}
	normalizedTargets, err := NormalizeTargetAgentIDs(targetAgentIDs)
	if err != nil {
		return Deployment{}, err
	}
	ts := now.UTC()
	targets := make([]DeploymentTarget, 0, len(normalizedTargets))
	for _, agentID := range normalizedTargets {
		targets = append(targets, DeploymentTarget{
			AgentID:   agentID,
			State:     TargetStateQueued,
			UpdatedAt: ts,
		})
	}
	summary, status := ComputeDeploymentSummary(targets)
	return Deployment{
		DeploymentID:   deploymentID,
		IdempotencyKey: idempotencyKey,
		RequestHash:    ComputeDeploymentRequestHash(rev.RevisionID, normalizedTargets, forceOverride),
		RevisionID:     rev.RevisionID,
		RevisionHash:   rev.SHA256,
		ForceOverride:  forceOverride,
		Status:         status,
		Summary:        summary,
		Targets:        targets,
		CreatedBy:      actorID,
		CreatedAt:      ts,
		UpdatedAt:      ts,
	}, nil
}
