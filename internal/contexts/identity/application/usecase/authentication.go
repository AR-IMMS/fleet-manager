package usecase

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// AuthenticateCredentialUseCase applies the connection authentication policy.
//
// It does not parse HTTP headers or assign HTTP status codes. Those concerns
// belong to the OpAMP transport adapter.
type AuthenticateCredentialUseCase struct {
	verifier port.IdentityVerifier
	timeout  time.Duration
}

// NewAuthenticateCredentialUseCase constructs an authenticator with a bounded verification time.
func NewAuthenticateCredentialUseCase(
	verifier port.IdentityVerifier,
	timeout time.Duration,
) (*AuthenticateCredentialUseCase, error) {
	if verifier == nil {
		return nil, fmt.Errorf("identity verifier is required")
	}

	if timeout <= 0 {
		return nil, fmt.Errorf("authentication timeout must be positive")
	}

	return &AuthenticateCredentialUseCase{
		verifier: verifier,
		timeout:  timeout,
	}, nil
}

// Execute verifies a credential before a connection is admitted.
//
// Rejected credentials and unavailable verification remain separate outcomes:
// the transport maps them to unauthorized and service-unavailable responses.
//
// The timeout is cooperative. Verifier implementations must propagate the
// supplied context to network calls instead of starting detached work.
func (a *AuthenticateCredentialUseCase) Execute(
	ctx context.Context,
	credential string,
) (domain.Principal, error) {
	if credential == "" {
		return domain.Principal{}, port.ErrUnauthenticated
	}

	verifyCtx, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()

	principal, err := a.verifier.Verify(verifyCtx, credential)

	// Discard late results, including successful results returned after cancellation.
	if verifyCtx.Err() != nil {
		return domain.Principal{}, port.ErrVerifierUnavailable
	}

	if err != nil {
		if errors.Is(err, port.ErrUnauthenticated) || errors.Is(err, domain.ErrCredentialRejected) {
			return domain.Principal{}, port.ErrUnauthenticated
		}

		// Do not expose arbitrary verifier error text: an adapter might include
		// sensitive upstream details in its error message.
		return domain.Principal{}, port.ErrVerifierUnavailable
	}

	if !principal.Valid() {
		return domain.Principal{}, port.ErrVerifierUnavailable
	}

	return principal, nil
}
