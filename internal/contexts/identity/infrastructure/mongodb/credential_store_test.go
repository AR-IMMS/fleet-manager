package mongodb

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

func TestCredentialInputsAndUnavailableStoreFailClosed(t *testing.T) {
	t.Parallel()
	verifier := &MongoCredentialStore{}
	agentID := domain.AgentID("bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5")
	if err := verifier.insertEnrollmentCredential(
		context.Background(), "enroll-1", agentID, "cred-1", "short-token", domain.ScopeOpAMPConnect, time.Now().UTC(), nil,
	); !errors.Is(err, errInvalidCredentialRecord) {
		t.Fatalf("short credential should be rejected, got %v", err)
	}
	if _, err := verifier.Verify(context.Background(), "short-token"); !errors.Is(err, domain.ErrCredentialRejected) {
		t.Fatalf("short OpAMP token should be rejected before persistence access, got %v", err)
	}
	if _, err := verifier.VerifyOTLP(context.Background(), "short-token"); !errors.Is(err, domain.ErrCredentialRejected) {
		t.Fatalf("short OTLP token should be rejected before persistence access, got %v", err)
	}
	if _, err := verifier.Verify(context.Background(), "long-enough-token-012345678901234567890123456"); !errors.Is(err, domain.ErrIdentityUnavailable) {
		t.Fatalf("unavailable store must fail closed on Verify, got %v", err)
	}
	if _, err := verifier.VerifyOTLP(context.Background(), "long-enough-token-012345678901234567890123456"); !errors.Is(err, domain.ErrIdentityUnavailable) {
		t.Fatalf("unavailable store must fail closed on VerifyOTLP, got %v", err)
	}
	principal, err := domain.NewPrincipal(agentID.String(), "enroll-1", "cred-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := verifier.BindAndAuthorize(context.Background(), principal, []byte("0123456789abcdef")); !errors.Is(err, domain.ErrIdentityUnavailable) {
		t.Fatalf("unavailable store must fail closed on BindAndAuthorize, got %v", err)
	}
}
