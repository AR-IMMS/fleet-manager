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
	DeploymentStatusScheduled             DeploymentStatus = "SCHEDULED"
	DeploymentStatusPaused                DeploymentStatus = "PAUSED"
	DeploymentStatusRolledBack            DeploymentStatus = "ROLLED_BACK"
	DeploymentStatusCancelled             DeploymentStatus = "CANCELLED"
)

// IsTerminal reports whether the deployment has reached a final lifecycle state.
func (s DeploymentStatus) IsTerminal() bool {
	return s == DeploymentStatusCompleted ||
		s == DeploymentStatusCompletedWithFailures ||
		s == DeploymentStatusRolledBack ||
		s == DeploymentStatusCancelled
}

const (
	StrategyImmediate = "immediate"
	StrategyCanary    = "canary"
	StrategyRolling   = "rolling"

	DefaultCanaryPercent           uint32 = 20
	MaxCanaryPercent               uint32 = 50
	DefaultFailureThresholdPercent uint32 = 20
)

// TargetState tracks the per-agent dispatch lifecycle state inside a bulk Deployment.
type TargetState string

const (
	TargetStateQueued     TargetState = "QUEUED"
	TargetStateDispatched TargetState = "DISPATCHED"
	TargetStateSkipped    TargetState = "SKIPPED"
)

const (
	SkipReasonOwnedByManual          = "OWNED_BY_MANUAL"
	SkipReasonAgentNotFoundOrRevoked = "AGENT_NOT_FOUND_OR_REVOKED"
	SkipReasonIncompatibleRuntime    = "INCOMPATIBLE_RUNTIME"
	SkipReasonDeploymentCancelled    = "DEPLOYMENT_CANCELLED"

	MaxDeploymentTargets           = 10000
	MaxIdempotencyKeyLength        = 128
	DefaultDeploymentListLimit     = 20
	MaxDeploymentListLimit         = 100
	DefaultDeploymentTargetListLim = 50
	MaxDeploymentTargetListLimit   = 100
	DefaultBulkFanOutConcurrency   = 8
)

var (
	ErrDeploymentNotFound         = errors.New("deployment not found")
	ErrDeploymentTargetNotFound   = errors.New("deployment target not found")
	ErrIdempotencyConflict        = errors.New("idempotency key already used with a different request payload")
	ErrDeploymentOwnershipChanged = errors.New("agent assignment is no longer owned by this deployment")
	ErrDeploymentNotPaused        = errors.New("deployment is not paused")
	ErrDeploymentAlreadyTerminal  = errors.New("deployment is already in a terminal state")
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
	Hostname           string
	ManagedBy          ManagedBy
	State              TargetState
	AssignmentState    AssignmentState
	SkipReason         string
	PreviousRevisionID string
	CanRollback        bool
	LastError          string
	WaveIndex          int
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
	DeploymentID            string
	IdempotencyKey          string
	RequestHash             string
	ConfigID                string
	RevisionID              string
	RevisionVersion         uint32
	RevisionHash            string
	ForceOverride           bool
	Status                  DeploymentStatus
	Strategy                string
	CanaryPercent           uint32
	WaveSize                uint32
	FailureThresholdPercent uint32
	AutoRollback            bool
	ScheduledAt             *time.Time
	CurrentWave             int
	TotalWaves              int
	PausedReason            string
	Summary                 DeploymentSummary
	Targets                 []DeploymentTarget
	CreatedBy               string
	CreatedAt               time.Time
	UpdatedAt               time.Time
}

// DeploymentOptions controls canary/wave phasing, scheduled start, and failure protection.
type DeploymentOptions struct {
	Strategy                string
	CanaryPercent           uint32
	WaveSize                uint32
	FailureThresholdPercent uint32
	AutoRollback            bool
	ScheduledAt             *time.Time
}

// Clone returns a deep copy of Deployment.
func (d Deployment) Clone() Deployment {
	d.Targets = slices.Clone(d.Targets)
	if d.ScheduledAt != nil {
		cp := d.ScheduledAt.UTC()
		d.ScheduledAt = &cp
	}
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
	return ComputeDeploymentRequestHashWithOptions(revisionID, targetIDs, forceOverride, DeploymentOptions{})
}

// ComputeDeploymentRequestHashWithOptions extends the idempotency request hash with rollout strategy options.
func ComputeDeploymentRequestHashWithOptions(revisionID string, targetIDs []string, forceOverride bool, opts DeploymentOptions) string {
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
	if opts.Strategy != "" || opts.CanaryPercent > 0 || opts.WaveSize > 0 || opts.FailureThresholdPercent > 0 || opts.AutoRollback || (opts.ScheduledAt != nil && !opts.ScheduledAt.IsZero()) {
		var schedUnix int64
		if opts.ScheduledAt != nil && !opts.ScheduledAt.IsZero() {
			schedUnix = opts.ScheduledAt.UTC().UnixMilli()
		}
		fmt.Fprintf(&b, "strategy=%s|canary=%d|wave=%d|thresh=%d|rb=%t|sched=%d|",
			strings.ToLower(strings.TrimSpace(opts.Strategy)),
			opts.CanaryPercent,
			opts.WaveSize,
			opts.FailureThresholdPercent,
			opts.AutoRollback,
			schedUnix,
		)
	}
	b.WriteString(strings.Join(sorted, ","))
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

// NormalizeAndValidateDeploymentOptions validates rollout strategy, canary %, wave size, failure threshold, and schedule.
func NormalizeAndValidateDeploymentOptions(opts DeploymentOptions, now time.Time) (DeploymentOptions, error) {
	strategy := strings.ToLower(strings.TrimSpace(opts.Strategy))
	if strategy == "" {
		if opts.CanaryPercent > 0 {
			strategy = StrategyCanary
		} else if opts.WaveSize > 0 {
			strategy = StrategyRolling
		} else {
			strategy = StrategyImmediate
		}
	}
	switch strategy {
	case StrategyImmediate:
		if opts.CanaryPercent > 0 {
			return DeploymentOptions{}, fmt.Errorf("%w: canary_percent cannot be set with immediate strategy", ErrInvalidRequest)
		}
	case StrategyCanary:
		if opts.CanaryPercent == 0 {
			opts.CanaryPercent = DefaultCanaryPercent
		}
		if opts.CanaryPercent > MaxCanaryPercent {
			return DeploymentOptions{}, fmt.Errorf("%w: canary_percent must be between 1 and %d", ErrInvalidRequest, MaxCanaryPercent)
		}
	case StrategyRolling:
		if opts.CanaryPercent > MaxCanaryPercent {
			return DeploymentOptions{}, fmt.Errorf("%w: canary_percent must be <= %d", ErrInvalidRequest, MaxCanaryPercent)
		}
	default:
		return DeploymentOptions{}, fmt.Errorf("%w: unsupported rollout strategy %q", ErrInvalidRequest, opts.Strategy)
	}
	if opts.FailureThresholdPercent > 100 {
		return DeploymentOptions{}, fmt.Errorf("%w: failure_threshold_percent must be between 0 and 100", ErrInvalidRequest)
	}
	if opts.FailureThresholdPercent == 0 {
		opts.FailureThresholdPercent = DefaultFailureThresholdPercent
	}
	var schedPtr *time.Time
	if opts.ScheduledAt != nil && !opts.ScheduledAt.IsZero() {
		sched := opts.ScheduledAt.UTC().Truncate(time.Millisecond)
		if sched.Before(now.UTC().Add(-5 * time.Minute)) {
			return DeploymentOptions{}, fmt.Errorf("%w: scheduled_at cannot be more than 5 minutes in the past", ErrInvalidRequest)
		}
		schedPtr = &sched
	}
	return DeploymentOptions{
		Strategy:                strategy,
		CanaryPercent:           opts.CanaryPercent,
		WaveSize:                opts.WaveSize,
		FailureThresholdPercent: opts.FailureThresholdPercent,
		AutoRollback:            opts.AutoRollback,
		ScheduledAt:             schedPtr,
	}, nil
}

// PartitionTargetWaves assigns a deterministic 0-based wave index to each normalized agent ID.
func PartitionTargetWaves(targetIDs []string, strategy string, canaryPercent, waveSize uint32) (map[string]int, int) {
	waveByAgent := make(map[string]int, len(targetIDs))
	n := len(targetIDs)
	if n == 0 {
		return waveByAgent, 1
	}
	switch strategy {
	case StrategyCanary:
		pct := canaryPercent
		if pct == 0 {
			pct = DefaultCanaryPercent
		}
		canaryCount := max(1, (n*int(pct)+99)/100)
		if canaryCount >= n {
			for _, id := range targetIDs {
				waveByAgent[id] = 0
			}
			return waveByAgent, 1
		}
		for i, id := range targetIDs {
			if i < canaryCount {
				waveByAgent[id] = 0
			} else {
				waveByAgent[id] = 1
			}
		}
		return waveByAgent, 2
	case StrategyRolling:
		size := int(waveSize)
		if size <= 0 {
			size = max(1, (n+3)/4)
		}
		totalWaves := (n + size - 1) / size
		for i, id := range targetIDs {
			waveByAgent[id] = i / size
		}
		return waveByAgent, totalWaves
	default:
		for _, id := range targetIDs {
			waveByAgent[id] = 0
		}
		return waveByAgent, 1
	}
}

// WaveTargetIDs returns agent IDs assigned to the requested wave index.
func (d Deployment) WaveTargetIDs(wave int) []string {
	var ids []string
	for _, t := range d.Targets {
		if t.WaveIndex == wave {
			ids = append(ids, t.AgentID)
		}
	}
	return ids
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

// CanResume reports whether a deployment may transition back to IN_PROGRESS.
func (d Deployment) CanResume() bool {
	return d.Status == DeploymentStatusPaused
}

// CanCancel reports whether a deployment may transition to CANCELLED.
func (d Deployment) CanCancel() bool {
	return d.Status == DeploymentStatusScheduled ||
		d.Status == DeploymentStatusPaused ||
		d.Status == DeploymentStatusInProgress
}

// ApplyCancellation transitions QUEUED targets to SKIPPED (DEPLOYMENT_CANCELLED),
// preserves DISPATCHED and already-SKIPPED targets, sets status to CANCELLED, and returns
// the number of QUEUED targets cancelled.
func (d *Deployment) ApplyCancellation(now time.Time) int {
	ts := now.UTC()
	cancelled := 0
	for i := range d.Targets {
		if d.Targets[i].State == TargetStateQueued {
			d.Targets[i].State = TargetStateSkipped
			d.Targets[i].SkipReason = SkipReasonDeploymentCancelled
			d.Targets[i].UpdatedAt = ts
			cancelled++
		}
	}
	d.Summary, _ = ComputeDeploymentSummary(d.Targets)
	d.Status = DeploymentStatusCancelled
	d.PausedReason = ""
	d.UpdatedAt = ts
	return cancelled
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
			if !a.UpdatedAt.IsZero() && a.UpdatedAt.After(dep.Targets[i].UpdatedAt) {
				dep.Targets[i].UpdatedAt = a.UpdatedAt
			}
			if a.LastError != "" {
				dep.Targets[i].LastError = a.LastError
			}
		} else {
			dep.Targets[i].AssignmentState = AssignmentStatePending
		}
	}
	prevStatus := dep.Status
	dep.Summary, dep.Status = ComputeDeploymentSummary(dep.Targets)
	if prevStatus == DeploymentStatusScheduled ||
		prevStatus == DeploymentStatusPaused ||
		prevStatus == DeploymentStatusRolledBack ||
		prevStatus == DeploymentStatusCancelled {
		dep.Status = prevStatus
	}
}

// NewDeployment constructs an immediate Deployment initialized with QUEUED targets.
func NewDeployment(
	deploymentID, idempotencyKey string,
	rev RevisionTarget,
	targetAgentIDs []string,
	forceOverride bool,
	actorID string,
	now time.Time,
) (Deployment, error) {
	return NewDeploymentWithOptions(deploymentID, idempotencyKey, rev, targetAgentIDs, forceOverride, DeploymentOptions{}, actorID, now)
}

// NewDeploymentWithOptions constructs an immutable-target-snapshot Deployment with optional
// canary/rolling waves, maintenance schedule, and automatic rollback metadata.
func NewDeploymentWithOptions(
	deploymentID, idempotencyKey string,
	rev RevisionTarget,
	targetAgentIDs []string,
	forceOverride bool,
	rawOpts DeploymentOptions,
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
	hasExplicitOpts := rawOpts.Strategy != "" || rawOpts.CanaryPercent > 0 || rawOpts.WaveSize > 0 || rawOpts.FailureThresholdPercent > 0 || rawOpts.AutoRollback || (rawOpts.ScheduledAt != nil && !rawOpts.ScheduledAt.IsZero())
	var opts DeploymentOptions
	var reqHash string
	if hasExplicitOpts {
		opts, err = NormalizeAndValidateDeploymentOptions(rawOpts, now)
		if err != nil {
			return Deployment{}, err
		}
		reqHash = ComputeDeploymentRequestHashWithOptions(rev.RevisionID, normalizedTargets, forceOverride, rawOpts)
	} else {
		opts = DeploymentOptions{
			Strategy:                StrategyImmediate,
			FailureThresholdPercent: DefaultFailureThresholdPercent,
		}
		reqHash = ComputeDeploymentRequestHash(rev.RevisionID, normalizedTargets, forceOverride)
	}

	waveByAgent, totalWaves := PartitionTargetWaves(normalizedTargets, opts.Strategy, opts.CanaryPercent, opts.WaveSize)
	ts := now.UTC()
	targets := make([]DeploymentTarget, 0, len(normalizedTargets))
	for _, agentID := range normalizedTargets {
		targets = append(targets, DeploymentTarget{
			AgentID:   agentID,
			State:     TargetStateQueued,
			WaveIndex: waveByAgent[agentID],
			UpdatedAt: ts,
		})
	}
	summary, status := ComputeDeploymentSummary(targets)
	if opts.ScheduledAt != nil && opts.ScheduledAt.After(ts) {
		status = DeploymentStatusScheduled
	}
	return Deployment{
		DeploymentID:            deploymentID,
		IdempotencyKey:          idempotencyKey,
		RequestHash:             reqHash,
		ConfigID:                rev.ConfigID,
		RevisionID:              rev.RevisionID,
		RevisionVersion:         rev.Version,
		RevisionHash:            rev.SHA256,
		ForceOverride:           forceOverride,
		Status:                  status,
		Strategy:                opts.Strategy,
		CanaryPercent:           opts.CanaryPercent,
		WaveSize:                opts.WaveSize,
		FailureThresholdPercent: opts.FailureThresholdPercent,
		AutoRollback:            opts.AutoRollback,
		ScheduledAt:             opts.ScheduledAt,
		CurrentWave:             0,
		TotalWaves:              totalWaves,
		Summary:                 summary,
		Targets:                 targets,
		CreatedBy:               actorID,
		CreatedAt:               ts,
		UpdatedAt:               ts,
	}, nil
}
