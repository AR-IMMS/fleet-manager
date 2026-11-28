package mongodb

import (
	"time"
)

const (
	invitationsCollectionName = "identity_enrollment_invitations"
	invitationEscrowName      = "identity_enrollment_invitation_escrow"
	attemptsCollectionName    = "identity_enrollment_attempts"
	gatesCollectionName       = "identity_enrollment_gates"
	gateOperationsName        = "identity_enrollment_gate_operations"
)

type invitationRecord struct {
	ID              string    `bson:"_id"`
	OperationID     string    `bson:"operation_id"`
	CorePrincipalID string    `bson:"core_principal_id"`
	IdempotencyHash string    `bson:"idempotency_hash"`
	Fingerprint     string    `bson:"fingerprint"`
	ActorID         string    `bson:"actor_id"`
	NodeID          string    `bson:"node_id"`
	InvitationID    string    `bson:"invitation_id"`
	TokenHash       string    `bson:"token_hash"`
	Status          string    `bson:"status"`
	ExpiresAt       time.Time `bson:"expires_at"`
	AgentID         string    `bson:"agent_id,omitempty"`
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
	CredentialID        string    `bson:"credential_id"`
	ExpiresAt           time.Time `bson:"expires_at"`
	InvitationTokenHash string    `bson:"invitation_token_hash"`
	RecoveryProofHash   string    `bson:"recovery_proof_hash"`
	ResultCiphertext    string    `bson:"result_ciphertext"`
	CreatedAt           time.Time `bson:"created_at"`
}

type gateRecord struct {
	NodeID               string   `bson:"_id"`
	Status               string   `bson:"status"`
	OperationID          string   `bson:"operation_id,omitempty"`
	Version              int64    `bson:"version"`
	Touch                int64    `bson:"touch"`
	BoundAgentIDs        []string `bson:"bound_agent_ids"`
	PendingOperationID   string   `bson:"pending_operation_id,omitempty"`
	PreviousState        string   `bson:"previous_state,omitempty"`
	LastOperationID      string   `bson:"last_operation_id,omitempty"`
	LastOperationVersion int64    `bson:"last_operation_version,omitempty"`
	LastOperationState   string   `bson:"last_operation_state,omitempty"`
}

type gateOperationRecord struct {
	OperationID string     `bson:"_id"`
	NodeID      string     `bson:"node_id"`
	Status      string     `bson:"status"`
	Gate        gateRecord `bson:"gate"`
}
