package domain

import (
	"errors"
	"fmt"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/shared/brancherr"
)

// RestartStatus tracks verified native OpAMP restart lifecycle.
type RestartStatus string

const (
	RestartStatusPending         RestartStatus = "PENDING"
	RestartStatusVerifiedHealthy RestartStatus = "VERIFIED_HEALTHY"
	RestartStatusFailed          RestartStatus = "FAILED"

	// DefaultRestartCooldown protects Agents against restart storms.
	DefaultRestartCooldown = 60 * time.Second
	// DefaultRestartVerifyTimeout bounds how long PENDING waits for new StartTimeUnixNano + Healthy.
	DefaultRestartVerifyTimeout = 30 * time.Second
)

var (
	// ErrRestartCooldown indicates a restart was requested inside the agent cooldown window.
	ErrRestartCooldown = errors.New("collector restart is in cooldown window")
	// ErrRestartUnsupported indicates the agent does not advertise AcceptsRestartCommand.
	ErrRestartUnsupported = errors.New("agent does not advertise AcceptsRestartCommand capability")
	// ErrOperationNotFound indicates unknown operation_id.
	ErrOperationNotFound = errors.New("restart operation not found")
	// ErrIdempotencyConflict indicates an Idempotency-Key reused for a different target agent.
	ErrIdempotencyConflict = errors.New("idempotency key conflicts with an existing restart operation")
	// ErrOperationsStoreUnavailable indicates MongoDB operations persistence error.
	ErrOperationsStoreUnavailable = errors.New("operations store unavailable")
)

// RestartOperation records durable intent, idempotency, cooldown, and health verification proof.
type RestartOperation struct {
	OperationID               string
	AgentID                   string
	IdempotencyKey            string
	ActorID                   string
	Status                    RestartStatus
	PreviousStartTimeUnixNano uint64
	NewStartTimeUnixNano      uint64
	RequestedAt               time.Time
	VerifyDeadline            time.Time
	VerifiedAt                time.Time
	LastError                 string
}

// EvaluateHealthReport checks whether a live OpAMP Health report proves restart completion.
// It never treats command dispatch alone as success: both StartTimeUnixNano change and Healthy=true are required.
func (op *RestartOperation) EvaluateHealthReport(healthy bool, reportedStartNano uint64, observedAt time.Time) bool {
	if op == nil || op.Status != RestartStatusPending {
		return false
	}
	if reportedStartNano > 0 && reportedStartNano != op.PreviousStartTimeUnixNano && healthy {
		op.Status = RestartStatusVerifiedHealthy
		op.NewStartTimeUnixNano = reportedStartNano
		op.VerifiedAt = observedAt.UTC()
		op.LastError = ""
		return true
	}
	if !op.VerifyDeadline.IsZero() && observedAt.After(op.VerifyDeadline) {
		op.Status = RestartStatusFailed
		op.NewStartTimeUnixNano = reportedStartNano
		op.LastError = fmt.Sprintf("timed out waiting for healthy post-restart StartTimeUnixNano change (prev=%d, observed=%d, healthy=%t)", op.PreviousStartTimeUnixNano, reportedStartNano, healthy)
		return true
	}
	return false
}

// CooldownBranchError returns a structured FailedPrecondition BranchError with RESTART_COOLDOWN reason.
func ErrRestartCooldownBranch(retryAfter time.Duration) error {
	secs := int(retryAfter.Seconds())
	if secs < 1 {
		secs = 1
	}
	return &brancherr.BranchError{
		Tag:      "BRANCH[G06-P02-RestartCooldown]",
		Kind:     brancherr.KindSafeFallback,
		Reason:   "RESTART_COOLDOWN",
		Fallback: fmt.Sprintf("Wait %ds before requesting another Collector restart", secs),
		Message:  fmt.Sprintf("%v: retry after %ds", ErrRestartCooldown, secs),
		Cause:    ErrRestartCooldown,
	}
}

// BRANCH[G06-P02-HostOSReboot] rejects host-OS reboot commands; Fleet only restarts the Collector via OpAMP.
func ErrHostOSReboot() error {
	return &brancherr.BranchError{
		Tag:      "BRANCH[G06-P02-HostOSReboot]",
		Kind:     brancherr.KindDeferred,
		Reason:   "DEFERRED_HOST_OS_REBOOT",
		Fallback: "Use RestartCollector to restart the Collector process via OpAMP",
		Message:  "host OS-level reboot is out of scope for Fleet Manager",
	}
}

// BRANCH[G06-P02-RemoteBinaryPackageUpgrade] rejects remote self-upgrade until Phase G09+.
func ErrRemoteBinaryPackageUpgrade() error {
	return &brancherr.BranchError{
		Tag:      "BRANCH[G06-P02-RemoteBinaryPackageUpgrade]",
		Kind:     brancherr.KindDeferred,
		Reason:   "DEFERRED_REMOTE_BINARY_PACKAGE_UPGRADE",
		Fallback: "Upgrade packaged Telemetry Agent via OS/Ansible release pipeline",
		Message:  "remote OpAMP package self-upgrade is deferred",
	}
}
