package mongodb

import (
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

const (
	invitationsCollectionName     = "identity_enrollment_invitations"
	invitationEscrowName          = "identity_enrollment_invitation_escrow"
	attemptsCollectionName        = "identity_enrollment_attempts"
	uninstallOutboxCollectionName = "identity_uninstall_outbox"
)

type agentRecord struct {
	ID                    string                 `bson:"_id"`
	RegisteredAt          time.Time              `bson:"registered_at"`
	LastSeenAt            *time.Time             `bson:"last_seen_at,omitempty"`
	EnrollmentID          string                 `bson:"enrollment_id,omitempty"`
	ObservationGeneration uint64                 `bson:"observation_generation,omitempty"`
	Observation           *domain.Observation    `bson:"observation,omitempty"`
	Discovery             *domain.AgentDiscovery `bson:"discovery,omitempty"`
	LifecycleStatus       string                 `bson:"lifecycle_status,omitempty"`
	StaleSince            *time.Time             `bson:"stale_since,omitempty"`
}

type enrollmentRecord struct {
	ID               string     `bson:"_id"`
	AgentID          string     `bson:"agent_id"`
	InvitationID     string     `bson:"invitation_id"`
	NodeID           string     `bson:"node_id,omitempty"`
	Status           string     `bson:"status"`
	EnrolledAt       time.Time  `bson:"enrolled_at"`
	RevokedAt        *time.Time `bson:"revoked_at,omitempty"`
	EventPublishedAt *time.Time `bson:"event_published_at,omitempty"`
}

type credentialRecord struct {
	ID             string     `bson:"_id"`
	EnrollmentID   string     `bson:"enrollment_id"`
	AgentID        string     `bson:"agent_id"`
	CredentialHash string     `bson:"credential_hash"`
	Scope          string     `bson:"scope"`
	Status         string     `bson:"status"`
	IssuedAt       time.Time  `bson:"issued_at"`
	ExpiresAt      *time.Time `bson:"expires_at,omitempty"`
	RevokedAt      *time.Time `bson:"revoked_at,omitempty"`
	InstanceUID    string     `bson:"instance_uid,omitempty"`
}

type invitationRecord struct {
	ID              string    `bson:"_id"`
	CorePrincipalID string    `bson:"core_principal_id"`
	IdempotencyHash string    `bson:"idempotency_hash"`
	Fingerprint     string    `bson:"fingerprint"`
	ActorID         string    `bson:"actor_id"`
	NodeID          string    `bson:"node_id"`
	TargetAgentID   string    `bson:"target_agent_id,omitempty"`
	InvitationID    string    `bson:"invitation_id"`
	TokenHash       string    `bson:"token_hash"`
	Status          string    `bson:"status"`
	ExpiresAt       time.Time `bson:"expires_at"`
	AgentID         string    `bson:"agent_id,omitempty"`
	EnrollmentID    string    `bson:"enrollment_id,omitempty"`
	CredentialID    string    `bson:"credential_id,omitempty"`
	CreatedAt       time.Time `bson:"created_at,omitempty"`
}

type invitationEscrow struct {
	InvitationID string    `bson:"_id"`
	Ciphertext   string    `bson:"ciphertext"`
	ExpiresAt    time.Time `bson:"expires_at"`
}

type attemptRecord struct {
	AttemptID           string    `bson:"attempt_id"`
	AgentID             string    `bson:"agent_id"`
	EnrollmentID        string    `bson:"enrollment_id"`
	CredentialID        string    `bson:"credential_id"`
	ExpiresAt           time.Time `bson:"expires_at"`
	InvitationTokenHash string    `bson:"invitation_token_hash"`
	RecoveryProofHash   string    `bson:"recovery_proof_hash"`
	ResultCiphertext    string    `bson:"result_ciphertext"`
	CreatedAt           time.Time `bson:"created_at"`
}

type uninstallOutboxRecord struct {
	ID           string     `bson:"_id"`
	AgentID      string     `bson:"agent_id"`
	NodeID       string     `bson:"node_id,omitempty"`
	Reason       string     `bson:"reason"`
	AgentVersion string     `bson:"agent_version,omitempty"`
	Purge        bool       `bson:"purge"`
	OccurredAt   time.Time  `bson:"occurred_at"`
	PublishedAt  *time.Time `bson:"published_at,omitempty"`
}
