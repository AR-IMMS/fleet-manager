package domain

import (
	"errors"
	"strings"
)

// ErrInvalidPrincipal indicates that authentication returned an unusable identity.
var ErrInvalidPrincipal = errors.New("invalid authenticated principal")

// ErrUIDConflict indicates a Supervisor UID is already bound to another installation.
var ErrUIDConflict = errors.New("supervisor instance UID conflict")

// ErrSessionUnauthorized indicates a credential or bound session is no longer active.
var ErrSessionUnauthorized = errors.New("identity session is not authorized")

// ErrCredentialRejected classifies missing, invalid, expired, or revoked credentials.
var ErrCredentialRejected = errors.New("credential rejected")

// ErrIdentityUnavailable classifies identity persistence failures.
var ErrIdentityUnavailable = errors.New("identity store unavailable")

// Principal identifies a Fleet Agent authorized to establish a connection,
// scoped to its exact enrollment generation and credential record.
//
// The Agent ID comes from a trusted identity verifier. An OpAMP instance
// UID is reported separately by the client and must never replace this identity.
type Principal struct {
	agentID      AgentID
	enrollmentID string
	credentialID string
}

// NewPrincipal creates an authenticated Agent principal with its exact enrollment
// generation and non-secret credential ID.
func NewPrincipal(agentID, enrollmentID, credentialID string) (Principal, error) {
	parsedID, err := ParseAgentID(agentID)
	if err != nil ||
		enrollmentID == "" || strings.TrimSpace(enrollmentID) != enrollmentID ||
		credentialID == "" || strings.TrimSpace(credentialID) != credentialID {
		return Principal{}, ErrInvalidPrincipal
	}

	return Principal{agentID: parsedID, enrollmentID: enrollmentID, credentialID: credentialID}, nil
}

// AgentID returns the canonical Fleet Agent identity.
func (p Principal) AgentID() AgentID {
	return p.agentID
}

// EnrollmentID returns the immutable trust generation bound to this credential.
func (p Principal) EnrollmentID() string {
	return p.enrollmentID
}

// CredentialID returns the non-secret record identifier used to fence sessions.
func (p Principal) CredentialID() string { return p.credentialID }

// Valid reports whether the principal can identify an authenticated Agent.
//
// The zero value is intentionally invalid, preventing an omitted verifier result
// from being accepted as an authenticated identity.
func (p Principal) Valid() bool {
	return p.agentID.Valid() &&
		p.enrollmentID != "" && strings.TrimSpace(p.enrollmentID) == p.enrollmentID &&
		p.credentialID != "" && strings.TrimSpace(p.credentialID) == p.credentialID
}
