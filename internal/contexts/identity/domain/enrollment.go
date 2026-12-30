package domain

import (
	"errors"
	"strings"
	"time"
)

var (
	ErrEnrollmentConflict         = errors.New("enrollment operation conflicts with existing state")
	ErrInvitationExpired          = errors.New("enrollment invitation is expired")
	ErrInvitationRejected         = errors.New("enrollment invitation is not valid")
	ErrEnrollmentRecoveryRejected = errors.New("enrollment recovery rejected")
	ErrEnrollmentNotFound         = errors.New("enrollment operation not found")
	ErrEnrollmentUnavailable      = errors.New("enrollment persistence unavailable")
)

// ActiveInvitationExistsError indicates an unexpired PENDING invitation
// already exists for the target Node.
type ActiveInvitationExistsError struct {
	ExistingInvitationID string
	ExpiresAt            time.Time
}

func (e *ActiveInvitationExistsError) Error() string {
	return "An active pending invitation already exists for this node/agent. Cancel it before generating a new one."
}

func (e *ActiveInvitationExistsError) Unwrap() error {
	return ErrEnrollmentConflict
}

type EnrollmentInvitationStatus string

const (
	InvitationPending   EnrollmentInvitationStatus = "PENDING"
	InvitationRedeemed  EnrollmentInvitationStatus = "REDEEMED"
	InvitationCancelled EnrollmentInvitationStatus = "CANCELLED"
	InvitationExpired   EnrollmentInvitationStatus = "EXPIRED"
)

// EnrollmentStatus represents the trust lifecycle of one enrollment generation.
type EnrollmentStatus string

const (
	EnrollmentActive  EnrollmentStatus = "ACTIVE"
	EnrollmentRevoked EnrollmentStatus = "REVOKED"
)

// Enrollment is an immutable trust generation for one Agent, optionally linked
// to an external Core Node reference.
type Enrollment struct {
	ID           string
	AgentID      AgentID
	InvitationID string
	NodeID       string
	Status       EnrollmentStatus
	EnrolledAt   time.Time
	RevokedAt    *time.Time
}

// EnrollmentInvitation is the in-memory result of a preapproved installation.
// Secret is returned only to the trusted Core caller and is encrypted by the
// persistence adapter while a pending replay remains allowed.
type EnrollmentInvitation struct {
	CorePrincipalID string
	IdempotencyHash string
	Fingerprint     string
	ActorID         string
	NodeID          string
	TargetAgentID   AgentID
	InvitationID    string
	Secret          string
	Status          EnrollmentInvitationStatus
	ExpiresAt       time.Time
	Replayed        bool
}

// EnrollmentAttempt is a durable one-time exchange. Result is encrypted by
// the persistence adapter so a proven retry can recover the same credential.
// EnrollmentAttempt records one invitation redemption and time-bounded recovery.
type EnrollmentAttempt struct {
	AttemptID           string
	AgentID             string
	EnrollmentID        string
	InvitationTokenHash string
	RecoveryProofHash   string
	RecoveryUntil       time.Time
	Result              EnrollmentResult
}

// OTLPCredential is issued separately for authenticated telemetry ingestion.
type OTLPCredential struct {
	ID        string
	Token     string
	Scope     string
	ExpiresAt *time.Time
}

// EnrollmentResult contains the one-time Fleet credential response.
type EnrollmentResult struct {
	AgentID             string
	NodeID              string
	InvitationID        string
	EnrollmentID        string
	CredentialID        string
	Credential          string
	OpAMPEndpoint       string
	CredentialExpiresAt *time.Time
	OTLPCredential      *OTLPCredential
}

// EnrollmentInstallation is a secret-free view of one Fleet Agent and its current
// or latest enrollment generation.
type EnrollmentInstallation struct {
	EnrollmentID     string
	InstallationID   string
	NodeID           string
	Status           string
	Connectivity     string
	LastSeenAt       *time.Time
	ConfigState      string
	ManagedBy        string
	OS               string
	OSVersion        string
	Env              string
	Hostname         string
	PrimaryIP        string
	CollectorVersion string
	StartedAt        *time.Time
	PolicyID         string
	PolicyName       string
}

// EnrollmentInvitationSummary is a secret-free view of an enrollment invitation.
type EnrollmentInvitationSummary struct {
	InvitationID  string
	NodeID        string
	Status        EnrollmentInvitationStatus
	ExpiresAt     time.Time
	TargetAgentID string
	AgentID       string
	EnrollmentID  string
	CreatedBy     string
	CreatedAt     time.Time
}

// CancelledInvitation reports the outcome of CancelInvitation including its NodeID.
type CancelledInvitation struct {
	InvitationID string
	NodeID       string
	Status       EnrollmentInvitationStatus
	Changed      bool
}

// InvitationChangedEvent reports a committed invitation creation or cancellation.
type InvitationChangedEvent struct {
	InvitationID string
	NodeID       string
	Status       EnrollmentInvitationStatus
	OccurredAt   time.Time
}

// Validate checks the non-secret fields required to persist an invitation.
func (i EnrollmentInvitation) Validate() error {
	for _, value := range []string{
		i.CorePrincipalID, i.IdempotencyHash, i.Fingerprint, i.ActorID,
		i.NodeID, i.InvitationID, i.Secret,
	} {
		if value == "" || strings.TrimSpace(value) != value {
			return ErrEnrollmentConflict
		}
	}
	if i.TargetAgentID != "" && !i.TargetAgentID.Valid() {
		return ErrEnrollmentConflict
	}
	if i.Status != InvitationPending || i.ExpiresAt.IsZero() {
		return ErrEnrollmentConflict
	}
	return nil
}
