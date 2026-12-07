package domain

import (
	"strings"
	"time"
)

// CredentialScope restricts a Fleet bearer credential to a single surface.
type CredentialScope string

const (
	ScopeOpAMPConnect CredentialScope = "opamp.connect"
	ScopeOTLPWrite    CredentialScope = "otlp.write"
)

// Valid reports whether the scope is a supported Fleet credential scope.
func (s CredentialScope) Valid() bool {
	return s == ScopeOpAMPConnect || s == ScopeOTLPWrite
}

// CredentialStatus represents the lifecycle state of one issued credential.
type CredentialStatus string

const (
	CredentialActive  CredentialStatus = "ACTIVE"
	CredentialRevoked CredentialStatus = "REVOKED"
)

// Valid reports whether the credential status is recognized.
func (s CredentialStatus) Valid() bool {
	return s == CredentialActive || s == CredentialRevoked
}

// Credential models a non-secret scoped authentication record bound to one
// exact enrollment generation and Agent.
type Credential struct {
	ID           string
	EnrollmentID string
	AgentID      AgentID
	Scope        CredentialScope
	Status       CredentialStatus
	IssuedAt     time.Time
	ExpiresAt    *time.Time
	RevokedAt    *time.Time
	InstanceUID  string
}

// Validate verifies required non-secret credential fields and scope invariants.
func (c Credential) Validate() error {
	if c.ID == "" || strings.TrimSpace(c.ID) != c.ID ||
		c.EnrollmentID == "" || strings.TrimSpace(c.EnrollmentID) != c.EnrollmentID ||
		!c.AgentID.Valid() || !c.Scope.Valid() || !c.Status.Valid() || c.IssuedAt.IsZero() {
		return ErrEnrollmentConflict
	}
	if c.Scope == ScopeOTLPWrite && c.InstanceUID != "" {
		return ErrEnrollmentConflict
	}
	return nil
}
