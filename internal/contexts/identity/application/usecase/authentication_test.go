package usecase

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// verifierFunc adapts a typed function to IdentityVerifier.
//
// Each test owns its verifier, avoiding shared state and external dependencies.
type verifierFunc func(context.Context, string) (domain.Principal, error)

func (f verifierFunc) Verify(
	ctx context.Context,
	credential string,
) (domain.Principal, error) {
	return f(ctx, credential)
}

// TestAuthenticateOutcomes verifies identity admission and error classification.
func TestAuthenticateOutcomes(t *testing.T) {
	t.Parallel()

	principal, err := domain.NewPrincipal("bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5", "enrollment-001", "credential-001")
	if err != nil {
		t.Fatalf("create principal: %v", err)
	}

	tests := []struct {
		name      string
		principal domain.Principal
		verifyErr error
		wantErr   error
	}{
		{
			name:      "authorized installation",
			principal: principal,
		},
		{
			name:      "rejected credential",
			verifyErr: port.ErrUnauthenticated,
			wantErr:   port.ErrUnauthenticated,
		},
		{
			name:      "wrapped authentication rejection",
			verifyErr: fmt.Errorf("rejected: %w", port.ErrUnauthenticated),
			wantErr:   port.ErrUnauthenticated,
		},
		{
			name:      "upstream failure is sanitized",
			verifyErr: errors.New("upstream error containing sensitive details"),
			wantErr:   port.ErrVerifierUnavailable,
		},
		{
			name:    "empty successful identity",
			wantErr: port.ErrVerifierUnavailable,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			verifier := verifierFunc(func(
				ctx context.Context,
				credential string,
			) (domain.Principal, error) {
				if credential != "test-credential" {
					t.Errorf("unexpected credential passed to verifier")
				}

				if _, ok := ctx.Deadline(); !ok {
					t.Error("verification context must have a deadline")
				}

				return tt.principal, tt.verifyErr
			})

			auth, err := NewAuthenticateCredentialUseCase(verifier, time.Second)
			if err != nil {
				t.Fatalf("NewAuthenticateCredentialUseCase() error: %v", err)
			}

			got, err := auth.Execute(context.Background(), "test-credential")
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("expected error %v, got %v", tt.wantErr, err)
			}

			if tt.wantErr != nil {
				if got.Valid() {
					t.Fatal("failed authentication must not return a valid principal")
				}
				return
			}

			if got.AgentID() != principal.AgentID() {
				t.Errorf("unexpected authenticated identity: %q", got.AgentID())
			}
		})
	}
}

// TestAuthenticateMissingCredential ensures invalid input never reaches Core.
func TestAuthenticateMissingCredential(t *testing.T) {
	t.Parallel()

	verifier := verifierFunc(func(
		context.Context,
		string,
	) (domain.Principal, error) {
		t.Fatal("verifier must not be called for an empty credential")
		return domain.Principal{}, nil
	})

	auth, err := NewAuthenticateCredentialUseCase(verifier, time.Second)
	if err != nil {
		t.Fatal(err)
	}

	_, err = auth.Execute(context.Background(), "")
	if !errors.Is(err, port.ErrUnauthenticated) {
		t.Fatalf("expected port.ErrUnauthenticated, got %v", err)
	}
}

// TestAuthenticateDiscardsLateSuccess prevents a verifier from admitting a
// connection after its authentication deadline has expired.
func TestAuthenticateDiscardsLateSuccess(t *testing.T) {
	t.Parallel()

	principal, err := domain.NewPrincipal("bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5", "enrollment-001", "credential-001")
	if err != nil {
		t.Fatal(err)
	}

	verifier := verifierFunc(func(
		ctx context.Context,
		_ string,
	) (domain.Principal, error) {
		<-ctx.Done()
		return principal, nil
	})

	auth, err := NewAuthenticateCredentialUseCase(verifier, 10*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}

	got, err := auth.Execute(context.Background(), "test-credential")
	if !errors.Is(err, port.ErrVerifierUnavailable) {
		t.Fatalf("expected port.ErrVerifierUnavailable, got %v", err)
	}

	if got.Valid() {
		t.Fatal("late success must not return an authenticated identity")
	}
}

// TestAuthenticatePropagatesCancellation verifies that canceled requests do not
// become authenticated even if the verifier returns a successful result.
func TestAuthenticatePropagatesCancellation(t *testing.T) {
	t.Parallel()

	verifier := verifierFunc(func(
		ctx context.Context,
		_ string,
	) (domain.Principal, error) {
		if !errors.Is(ctx.Err(), context.Canceled) {
			t.Error("verifier must receive the canceled context")
		}
		return domain.Principal{}, ctx.Err()
	})

	auth, err := NewAuthenticateCredentialUseCase(verifier, time.Second)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err = auth.Execute(ctx, "test-credential")
	if !errors.Is(err, port.ErrVerifierUnavailable) {
		t.Fatalf("expected port.ErrVerifierUnavailable, got %v", err)
	}
}

func TestNewAuthenticatorRejectsInvalidDependencies(t *testing.T) {
	t.Parallel()

	if _, err := NewAuthenticateCredentialUseCase(nil, time.Second); err == nil {
		t.Error("expected missing verifier to be rejected")
	}

	verifier := verifierFunc(func(
		context.Context,
		string,
	) (domain.Principal, error) {
		return domain.Principal{}, nil
	})

	if _, err := NewAuthenticateCredentialUseCase(verifier, 0); err == nil {
		t.Error("expected non-positive timeout to be rejected")
	}
}
