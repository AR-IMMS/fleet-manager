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

// gateRecord is the current concurrency barrier for a Node. Version fences
// ownership changes; Touch forces enrollment writes to conflict with gate writes.
// PreviousState and LastOperation fields remain for pre-FM04 compatibility.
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

const (
	gateOperationChange     = "CHANGE"
	gateOperationTransition = "TRANSITION"
)

// gateOperationRecord stores canonical business outcomes, not workflow state.
// OperationID is globally unique within the gate operation collection. Legacy
// CHANGE records have no Kind and retain their original Gate/Status fields.
// TRANSITION records are acquired when Transition exists and completed when
// Completion exists. The acquisition snapshot is never overwritten.
type gateOperationRecord struct {
	OperationID string                  `bson:"_id"`
	NodeID      string                  `bson:"node_id"`
	Kind        string                  `bson:"kind,omitempty"`
	Status      string                  `bson:"status,omitempty"`
	Gate        gateRecord              `bson:"gate,omitempty"`
	Transition  *gateTransitionSnapshot `bson:"transition,omitempty"`
	Completion  *gateCompletionResult   `bson:"completion,omitempty"`
	Unlinked    bool                    `bson:"unlinked,omitempty"` // Canonical success for the immutable transition target.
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
	return port.EnrollmentGateTransition{NodeID: nodeID, OperationID: operationID, Version: s.Version,
		PreviousState: domain.EnrollmentGateStatus(s.PreviousState), ActiveInstallationID: s.ActiveInstallationID, ActiveBindingID: s.ActiveBindingID}
}

// gateCompletionResult records the requested terminal state and the resulting
// gate version. A conflicting retry must not overwrite this outcome.
type gateCompletionResult struct {
	TargetState      string `bson:"target_state"`
	ResultingVersion int64  `bson:"resulting_version"`
}
