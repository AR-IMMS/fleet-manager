package port

import (
	"context"
	"errors"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

var (
	// ErrUnauthenticated means the credential is missing, invalid, expired,
	// revoked, or otherwise not authorized to establish a connection.
	ErrUnauthenticated = errors.New("agent authentication rejected")

	// ErrVerifierUnavailable means authentication could not be completed.
	// The transport must reject the connection rather than assume authorization.
	ErrVerifierUnavailable = errors.New("identity verifier unavailable")
)

// IdentityVerifier resolves a credential into an authorized Fleet identity.
//
// Implementations must honor context cancellation, avoid logging credentials,
// and return ErrUnauthenticated for rejected credentials. Infrastructure failures
// must remain distinguishable from authentication rejection.
//
// Fleet credential-authority adapters implement this port. Tests use a deterministic fake.
type IdentityVerifier interface {
	Verify(ctx context.Context, credential string) (domain.Principal, error)
}

// OTLPVerifier resolves a per-Agent bearer without issuing or caching it.
type OTLPVerifier interface {
	VerifyOTLP(context.Context, string) (domain.OTLPIdentity, error)
}

// SessionAuthorizer binds a Supervisor UID after authentication and fences
// every later message against current credential status and UID ownership.
type SessionAuthorizer interface {
	BindAndAuthorize(ctx context.Context, principal domain.Principal, uid []byte) error
}

// CredentialRevoker fences all active credentials for one installation.
type CredentialRevoker interface {
	RevokeAgent(context.Context, string) error
}

// RevokeEnrollmentCommand identifies an immutable credential generation.
// ExpectedBindingID is the OpAMP credential ID captured by the enrollment gate,
// not the mutable Agent ID or the Core business binding ID.
type RevokeEnrollmentCommand struct {
	AgentID           string
	NodeID            string
	ExpectedBindingID string
}

// EnrollmentCredentialRevoker atomically revokes exactly one credential pair.
// Repeating a successful command must not affect a later enrollment. Missing,
// inconsistent or unpaired records must be rejected without mutation.
// This port does not release Node ownership or complete enrollment gates.
type EnrollmentCredentialRevoker interface {
	RevokeEnrollment(context.Context, RevokeEnrollmentCommand) error
}
