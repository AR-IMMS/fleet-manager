package domain

import (
	"errors"
	"testing"
)

func TestNewPrincipal(t *testing.T) {
	t.Parallel()

	agentID := "bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5"
	principal, err := NewPrincipal(agentID, "enrollment-001", "credential-001")
	if err != nil {
		t.Fatalf("NewPrincipal() error: %v", err)
	}

	if !principal.Valid() {
		t.Fatal("expected a valid principal")
	}

	if principal.AgentID().String() != agentID {
		t.Errorf("unexpected agent identity: %q", principal.AgentID())
	}
	if principal.EnrollmentID() != "enrollment-001" {
		t.Errorf("unexpected enrollment identity: %q", principal.EnrollmentID())
	}
	if principal.CredentialID() != "credential-001" {
		t.Errorf("unexpected credential identity: %q", principal.CredentialID())
	}
}

// TestNewPrincipalRejectsInvalidIdentity prevents ambiguous identity values.
func TestNewPrincipalRejectsInvalidIdentity(t *testing.T) {
	t.Parallel()

	for _, identity := range []string{"", " ", "installation-001", "BFBFE8C8-2BF5-4B77-86B0-29071C9CA1E5", " bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5"} {
		t.Run(identity, func(t *testing.T) {
			t.Parallel()

			_, err := NewPrincipal(identity, "enrollment-001", "credential-001")
			if !errors.Is(err, ErrInvalidPrincipal) {
				t.Fatalf("expected ErrInvalidPrincipal, got %v", err)
			}
		})
	}
}

func TestNewPrincipalRequiresEnrollmentAndCredentialID(t *testing.T) {
	t.Parallel()
	agentID := "bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5"
	if _, err := NewPrincipal(agentID, "", "credential-001"); !errors.Is(err, ErrInvalidPrincipal) {
		t.Fatalf("expected ErrInvalidPrincipal for missing enrollment ID, got %v", err)
	}
	if _, err := NewPrincipal(agentID, "enrollment-001", ""); !errors.Is(err, ErrInvalidPrincipal) {
		t.Fatalf("expected ErrInvalidPrincipal for missing credential ID, got %v", err)
	}
}

func TestZeroPrincipalIsInvalid(t *testing.T) {
	t.Parallel()

	var principal Principal
	if principal.Valid() {
		t.Fatal("zero-value principal must not authenticate an Agent")
	}
}
