// Package domain models single-owner Agent configuration assignments and state transitions.
package domain

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/shared/brancherr"
)

// ManagedBy records which authority currently owns an Agent's desired config.
type ManagedBy string

const (
	ManagedByManual ManagedBy = "MANUAL"
	ManagedByPolicy ManagedBy = "POLICY"
)

// AssignmentState represents the 3-state derived convergence of an Assignment.
type AssignmentState string

const (
	AssignmentStatePending   AssignmentState = "PENDING"
	AssignmentStateConverged AssignmentState = "CONVERGED"
	AssignmentStateError     AssignmentState = "ERROR"
)

const MaxLastErrorLength = 512

var (
	ErrAssignmentNotFound        = errors.New("agent assignment not found")
	ErrRevisionNotFound          = errors.New("configuration revision not found")
	ErrAgentOffline              = errors.New("agent does not have an active OpAMP connection")
	ErrIncompatibleRuntime       = errors.New("agent runtime does not satisfy required components")
	ErrNoPreviousRevision        = errors.New("assignment has no previous revision to roll back to")
	ErrOwnedByManual             = errors.New("agent is owned by MANUAL assignment")
	ErrAssignmentVersionConflict = errors.New("agent assignment concurrent modification conflict")
	ErrInvalidRequest            = errors.New("rollout request is invalid")
	ErrStoreUnavailable          = errors.New("rollout persistence is unavailable")
	ErrDeliveryFailed            = errors.New("remote config delivery over OpAMP failed")
)

// ErrNonLinuxRemoteConfig rejects remote config push for unsupported OS targets.
func ErrNonLinuxRemoteConfig(osName string) error {
	// BRANCH[G02-P05-NonLinuxRemoteConfig]
	msg := "remote config delivery supports Linux targets only"
	if osName != "" {
		msg = fmt.Sprintf("remote config delivery supports Linux targets only (agent os=%s)", osName)
	}
	return brancherr.NewSafeFallback(
		"NON_LINUX_REMOTE_CONFIG_UNSUPPORTED",
		"BRANCH[G02-P05-NonLinuxRemoteConfig]",
		"USE_LINUX_AGENT_ONLY",
		msg,
		ErrIncompatibleRuntime,
	)
}

// ErrConfigFragmentComposition marks deferred multi-fragment config merging.
func ErrConfigFragmentComposition() error {
	// BRANCH[G02-P05-ConfigFragmentComposition]
	return brancherr.NewDeferred(
		"CONFIG_FRAGMENT_COMPOSITION_DEFERRED",
		"BRANCH[G02-P05-ConfigFragmentComposition]",
		"multi-fragment config composition is deferred; supply a complete revision",
	)
}

// ErrMetricTriggeredAutoRollback marks deferred OTLP metric anomaly rollback.
func ErrMetricTriggeredAutoRollback() error {
	// BRANCH[G02-P06-MetricTriggeredAutoRollback]
	return brancherr.NewDeferred(
		"METRIC_AUTO_ROLLBACK_DEFERRED",
		"BRANCH[G02-P06-MetricTriggeredAutoRollback]",
		"metric-triggered automatic rollback is deferred; trigger explicit rollback",
	)
}

// Assignment holds the single active owner and convergence hashes for one Agent.
type Assignment struct {
	AgentID            string
	EnrollmentID       string
	ManagedBy          ManagedBy
	OwnerID            string
	DesiredRevisionID  string
	DesiredHash        string
	PreviousRevisionID string
	ReportedHash       string
	EffectiveHash      string
	ReportedStatus     string
	ReportedHealthy    bool
	State              AssignmentState
	LastError          string
	UpdatedBy          string
	UpdatedAt          time.Time
	EffectiveAt        time.Time
	Version            int64
}

// DeriveState computes the 3-state declarative assignment status from desired and reported evidence.
func (a Assignment) DeriveState() AssignmentState {
	if a.ReportedStatus == "FAILED" {
		return AssignmentStateError
	}
	if a.DesiredHash != "" &&
		a.ReportedHash == a.DesiredHash &&
		a.ReportedStatus == "APPLIED" &&
		a.ReportedHealthy {
		return AssignmentStateConverged
	}
	return AssignmentStatePending
}

// RevisionTarget captures the immutable revision metadata needed for an assignment.
type RevisionTarget struct {
	ConfigID   string
	RevisionID string
	Version    uint32
	SHA256     string
}

// StatusReport represents an OpAMP status/effective/health update for reconciliation.
type StatusReport struct {
	EnrollmentID           string
	HasRemoteConfigStatus  bool
	ReportedHashHex        string
	Status                 string
	ErrorMessage           string
	EffectiveConfigPresent bool
	EffectiveConfigHashHex string
	CurrentHealthy         bool
	ReportedAt             time.Time
}

// CanOverrideManual enforces fixed ownership precedence:
// MANUAL blocks POLICY always, and blocks another MANUAL assign unless forceOverride is true.
func CanOverrideManual(existing *Assignment, managedBy ManagedBy, forceOverride bool) error {
	if existing == nil || existing.ManagedBy != ManagedByManual {
		return nil
	}
	if managedBy == ManagedByPolicy || !forceOverride {
		return ErrOwnedByManual
	}
	return nil
}

// PrepareAssign builds or updates an Assignment in PENDING state prior to OpAMP delivery.
func PrepareAssign(
	existing *Assignment,
	agentID, enrollmentID string,
	rev RevisionTarget,
	managedBy ManagedBy,
	ownerID, actorID string,
	now time.Time,
) (Assignment, error) {
	return PrepareAssignWithOverride(existing, agentID, enrollmentID, rev, managedBy, ownerID, actorID, managedBy == ManagedByManual, now)
}

// PrepareAssignWithOverride behaves like PrepareAssign while honoring forceOverride.
func PrepareAssignWithOverride(
	existing *Assignment,
	agentID, enrollmentID string,
	rev RevisionTarget,
	managedBy ManagedBy,
	ownerID, actorID string,
	forceOverride bool,
	now time.Time,
) (Assignment, error) {
	if !IsValidUUID(agentID) {
		return Assignment{}, fmt.Errorf("%w: agent_id must be a canonical lowercase UUID", ErrInvalidRequest)
	}
	if enrollmentID == "" {
		return Assignment{}, fmt.Errorf("%w: enrollment_id is required", ErrInvalidRequest)
	}
	if !IsValidUUID(rev.RevisionID) || !IsValidSHA256Hex(rev.SHA256) {
		return Assignment{}, fmt.Errorf("%w: invalid revision target", ErrInvalidRequest)
	}
	if err := ValidateActorID(actorID); err != nil {
		return Assignment{}, err
	}
	if managedBy != ManagedByManual && managedBy != ManagedByPolicy {
		return Assignment{}, fmt.Errorf("%w: invalid managed_by authority", ErrInvalidRequest)
	}
	if err := CanOverrideManual(existing, managedBy, forceOverride); err != nil {
		return Assignment{}, err
	}

	var prevRevisionID string
	var version int64
	if existing != nil {
		version = existing.Version
		prevRevisionID = existing.PreviousRevisionID
		if existing.DesiredRevisionID != "" &&
			existing.DesiredRevisionID != rev.RevisionID &&
			(existing.DeriveState() == AssignmentStateConverged || existing.ReportedStatus == "APPLIED") {
			prevRevisionID = existing.DesiredRevisionID
		}
	}

	if ownerID == "" {
		ownerID = actorID
	}

	out := Assignment{
		AgentID:            agentID,
		EnrollmentID:       enrollmentID,
		ManagedBy:          managedBy,
		OwnerID:            ownerID,
		DesiredRevisionID:  rev.RevisionID,
		DesiredHash:        rev.SHA256,
		PreviousRevisionID: prevRevisionID,
		ReportedStatus:     "UNSET",
		ReportedHealthy:    false,
		UpdatedBy:          actorID,
		UpdatedAt:          now.UTC(),
		Version:            version,
	}
	out.State = out.DeriveState()
	return out, nil
}

// MarkAlreadyEffective preserves live converged state when re-assigning an already-applied hash.
func (a *Assignment) MarkAlreadyEffective(reportedHashHex, effectiveHashHex string, now time.Time) {
	a.ReportedHash = reportedHashHex
	a.EffectiveHash = effectiveHashHex
	a.ReportedStatus = "APPLIED"
	a.ReportedHealthy = true
	a.State = a.DeriveState()
	a.LastError = ""
	if a.EffectiveAt.IsZero() {
		a.EffectiveAt = now.UTC()
	}
	a.UpdatedAt = now.UTC()
}

// ApplyStatusReport updates reported fields and recomputes DeriveState while ignoring stale hashes.
func (a *Assignment) ApplyStatusReport(r StatusReport) bool {
	if a == nil || a.DesiredHash == "" {
		return false
	}
	if a.EnrollmentID != "" && r.EnrollmentID != "" && r.EnrollmentID != a.EnrollmentID {
		return false
	}
	now := r.ReportedAt.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}

	if r.HasRemoteConfigStatus {
		if r.ReportedHashHex == "" || r.ReportedHashHex != a.DesiredHash {
			// Ignore stale reports belonging to an earlier revision.
			return false
		}
		a.ReportedHash = r.ReportedHashHex
		switch r.Status {
		case "APPLYING":
			a.ReportedStatus = "APPLYING"
			a.ReportedHealthy = r.CurrentHealthy
			a.LastError = ""
			if r.EffectiveConfigPresent && r.EffectiveConfigHashHex != "" {
				a.EffectiveHash = r.EffectiveConfigHashHex
			}
			a.State = a.DeriveState()
			a.UpdatedAt = now
			return true
		case "FAILED":
			a.ReportedStatus = "FAILED"
			a.ReportedHealthy = r.CurrentHealthy
			a.LastError = truncateError(r.ErrorMessage)
			a.EffectiveAt = time.Time{}
			a.State = a.DeriveState()
			a.UpdatedAt = now
			return true
		case "APPLIED":
			a.ReportedStatus = "APPLIED"
			a.ReportedHealthy = r.CurrentHealthy
			a.LastError = ""
			if r.EffectiveConfigPresent && r.EffectiveConfigHashHex != "" {
				a.EffectiveHash = r.EffectiveConfigHashHex
			}
			a.State = a.DeriveState()
			if a.State == AssignmentStateConverged && a.EffectiveAt.IsZero() {
				a.EffectiveAt = now
			}
			a.UpdatedAt = now
			return true
		default:
			return false
		}
	}

	// Subsequent EffectiveConfig or Health messages for the active DesiredHash.
	if a.ReportedHash == a.DesiredHash {
		changed := false
		if r.EffectiveConfigPresent && r.EffectiveConfigHashHex != "" && a.EffectiveHash != r.EffectiveConfigHashHex {
			a.EffectiveHash = r.EffectiveConfigHashHex
			changed = true
		}
		if a.ReportedHealthy != r.CurrentHealthy {
			a.ReportedHealthy = r.CurrentHealthy
			changed = true
		}
		nextState := a.DeriveState()
		if nextState != a.State {
			a.State = nextState
			changed = true
		}
		if a.State == AssignmentStateConverged && a.EffectiveAt.IsZero() {
			a.EffectiveAt = now
			changed = true
		}
		if changed {
			a.UpdatedAt = now
		}
		return changed
	}
	return false
}

// DetectDrift reports whether a POLICY-managed converged Assignment diverged from its baseline hashes.
func (a Assignment) DetectDrift(effectiveHashHex, reportedHashHex string, hasRemoteStatus bool) bool {
	if a.ManagedBy != ManagedByPolicy || a.DeriveState() != AssignmentStateConverged || a.DesiredHash == "" {
		return false
	}
	if effectiveHashHex != "" && a.EffectiveHash != "" && effectiveHashHex != a.EffectiveHash {
		return true
	}
	if reportedHashHex != "" && reportedHashHex != a.DesiredHash {
		return true
	}
	if hasRemoteStatus && reportedHashHex == "" {
		return false
	}
	return false
}

// ReleaseManual transitions MANUAL ownership lock into POLICY-available mode without pushing config.
func (a *Assignment) ReleaseManual(actorID string, now time.Time) (bool, error) {
	if err := ValidateActorID(actorID); err != nil {
		return false, err
	}
	if a.ManagedBy != ManagedByManual {
		return false, nil
	}
	a.ManagedBy = ManagedByPolicy
	a.OwnerID = ""
	a.UpdatedBy = actorID
	a.UpdatedAt = now.UTC()
	return true, nil
}

// ValidateActorID verifies a printable ASCII actor string up to 128 bytes.
func ValidateActorID(actorID string) error {
	if actorID == "" || strings.TrimSpace(actorID) != actorID || len(actorID) > 128 {
		return fmt.Errorf("%w: invalid actor ID", ErrInvalidRequest)
	}
	for _, r := range actorID {
		if r < 0x20 || r > 0x7e {
			return fmt.Errorf("%w: actor ID must contain printable ASCII", ErrInvalidRequest)
		}
	}
	return nil
}

// IsValidUUID checks canonical lowercase UUID formatting.
func IsValidUUID(id string) bool {
	if len(id) != 36 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
				return false
			}
		}
	}
	return true
}

// IsValidSHA256Hex validates a 64-character lowercase hex digest.
func IsValidSHA256Hex(v string) bool {
	if len(v) != 64 {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func truncateError(msg string) string {
	trimmed := strings.TrimSpace(msg)
	if len(trimmed) <= MaxLastErrorLength {
		return trimmed
	}
	return strings.TrimSpace(trimmed[:MaxLastErrorLength])
}
