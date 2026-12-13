package mongodb

import (
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

const (
	invitationsCollectionName = "identity_enrollment_invitations"
	invitationEscrowName      = "identity_enrollment_invitation_escrow"
	attemptsCollectionName    = "identity_enrollment_attempts"
	gatesCollectionName       = "identity_enrollment_gates"
	gateOperationsName        = "identity_enrollment_gate_operations"
)

type agentRecord struct {
	ID                    string              `bson:"_id"`
	RegisteredAt          time.Time           `bson:"registered_at"`
	LastSeenAt            *time.Time          `bson:"last_seen_at,omitempty"`
	EnrollmentID          string              `bson:"enrollment_id,omitempty"`
	ObservationGeneration uint64              `bson:"observation_generation,omitempty"`
	Observation           *domain.Observation `bson:"observation,omitempty"`
}

type enrollmentRecord struct {
	ID           string     `bson:"_id"`
	AgentID      string     `bson:"agent_id"`
	InvitationID string     `bson:"invitation_id"`
	NodeID       string     `bson:"node_id,omitempty"`
	Status       string     `bson:"status"`
	EnrolledAt   time.Time  `bson:"enrolled_at"`
	RevokedAt    *time.Time `bson:"revoked_at,omitempty"`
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
	OperationID     string    `bson:"operation_id"`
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

// gateRecord is the current concurrency barrier for a Node. Version fences
// ownership changes; Touch forces enrollment writes to conflict with gate writes.
type gateRecord struct {
	NodeID             string   `bson:"_id"`
	Status             string   `bson:"status"`
	Version            int64    `bson:"version"`
	Touch              int64    `bson:"touch"`
	BoundAgentIDs      []string `bson:"bound_agent_ids"`
	PendingOperationID string   `bson:"pending_operation_id,omitempty"`
	PreviousState      string   `bson:"previous_state,omitempty"`
}

const gateOperationTransition = "TRANSITION"

// gateOperationRecord stores canonical business outcomes, not workflow state.
// OperationID is globally unique within the gate operation collection.
// TRANSITION records are acquired when Transition exists and completed when
// Completion exists. The acquisition snapshot is never overwritten.
type gateOperationRecord struct {
	OperationID string                  `bson:"_id"`
	NodeID      string                  `bson:"node_id"`
	Kind        string                  `bson:"kind"`
	Transition  *gateTransitionSnapshot `bson:"transition,omitempty"`
	Completion  *gateCompletionResult   `bson:"completion,omitempty"`
	Unlinked    bool                    `bson:"unlinked,omitempty"`
}

// gateTransitionSnapshot captures the exact binding and prior gate state at
// acquisition. Empty binding IDs mean no active OpAMP binding was observed.
type gateTransitionSnapshot struct {
	Version              int64  `bson:"version"`
	PreviousState        string `bson:"previous_state"`
	ActiveInstallationID string `bson:"active_installation_id,omitempty"`
	ActiveBindingID      string `bson:"active_binding_id,omitempty"`
}

// toPort reconstructs the canonical response without reading mutable gate state.
func (s gateTransitionSnapshot) toPort(nodeID, operationID string) port.EnrollmentGateTransition {
	return port.EnrollmentGateTransition{
		NodeID: nodeID, OperationID: operationID, Version: s.Version,
		PreviousState:        domain.EnrollmentGateStatus(s.PreviousState),
		ActiveInstallationID: s.ActiveInstallationID,
		ActiveBindingID:      s.ActiveBindingID,
	}
}

// gateCompletionResult records the requested terminal state and the resulting
// gate version. A conflicting retry must not overwrite this outcome.
type gateCompletionResult struct {
	TargetState      string `bson:"target_state"`
	ResultingVersion int64  `bson:"resulting_version"`
}
