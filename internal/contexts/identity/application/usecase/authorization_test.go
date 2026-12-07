package usecase

import (
	"context"
	"errors"
	"testing"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

func TestAuthorizeSupervisorMessageValidatesAndCopiesUID(t *testing.T) {
	t.Parallel()
	const testAgentID = "bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5"
	principal, err := domain.NewPrincipal(testAgentID, "enrollment-1", "credential-1")
	if err != nil {
		t.Fatal(err)
	}
	var received []byte
	authorizer := sessionAuthorizerFunc(func(_ context.Context, got domain.Principal, uid []byte) error {
		if got.AgentID() != testAgentID || got.EnrollmentID() != "enrollment-1" || got.CredentialID() != "credential-1" {
			t.Fatalf("unexpected principal: %#v", got)
		}
		received = uid
		return nil
	})
	uid := []byte("0123456789abcdef")
	if err := (AuthorizeSupervisorSessionUseCase{Authorizer: authorizer}).Execute(context.Background(), principal, uid); err != nil {
		t.Fatal(err)
	}
	uid[0] = 'x'
	if received[0] != '0' {
		t.Fatal("authorizer received caller-owned UID memory")
	}
}

func TestAuthorizeSupervisorMessageRejectsInvalidUIDAndRevocation(t *testing.T) {
	t.Parallel()
	principal, _ := domain.NewPrincipal("bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5", "enrollment-1", "credential-1")
	called := false
	authorizer := sessionAuthorizerFunc(func(context.Context, domain.Principal, []byte) error {
		called = true
		return domain.ErrSessionUnauthorized
	})
	if err := (AuthorizeSupervisorSessionUseCase{Authorizer: authorizer}).Execute(context.Background(), principal, []byte("short")); !errors.Is(err, domain.ErrSessionUnauthorized) {
		t.Fatalf("invalid UID should fail closed, got %v", err)
	}
	if called {
		t.Fatal("invalid UID reached persistence adapter")
	}
	if err := (AuthorizeSupervisorSessionUseCase{Authorizer: authorizer}).Execute(context.Background(), principal, []byte("0123456789abcdef")); !errors.Is(err, domain.ErrSessionUnauthorized) {
		t.Fatalf("revoked session should be denied, got %v", err)
	}
}

type sessionAuthorizerFunc func(context.Context, domain.Principal, []byte) error

func (f sessionAuthorizerFunc) BindAndAuthorize(ctx context.Context, principal domain.Principal, uid []byte) error {
	return f(ctx, principal, uid)
}

type otlpVerifierFunc func(context.Context, string) (domain.OTLPIdentity, error)

func (f otlpVerifierFunc) VerifyOTLP(ctx context.Context, credential string) (domain.OTLPIdentity, error) {
	return f(ctx, credential)
}

func TestIntrospectOTLPCredentialUseCasePreservesAuthorityResult(t *testing.T) {
	t.Parallel()
	want := domain.OTLPIdentity{AgentID: "agent-1", CredentialID: "credential-1", Scope: "otlp.write"}
	uc := IntrospectOTLPCredentialUseCase{Verifier: otlpVerifierFunc(func(_ context.Context, credential string) (domain.OTLPIdentity, error) {
		if credential != "test-credential" {
			t.Fatal("credential changed before verification")
		}
		return want, nil
	})}
	got, err := uc.Execute(context.Background(), "test-credential")
	if err != nil || got != want {
		t.Fatalf("identity=%+v err=%v", got, err)
	}
}

func TestIntrospectOTLPCredentialUseCasePreservesRejectionAndFailsClosed(t *testing.T) {
	t.Parallel()
	uc := IntrospectOTLPCredentialUseCase{Verifier: otlpVerifierFunc(func(context.Context, string) (domain.OTLPIdentity, error) {
		return domain.OTLPIdentity{}, domain.ErrCredentialRejected
	})}
	if _, err := uc.Execute(context.Background(), "test-credential"); !errors.Is(err, domain.ErrCredentialRejected) {
		t.Fatalf("credential rejection changed: %v", err)
	}
	if _, err := (IntrospectOTLPCredentialUseCase{}).Execute(context.Background(), "test-credential"); !errors.Is(err, port.ErrVerifierUnavailable) {
		t.Fatalf("missing verifier must fail closed: %v", err)
	}
}
