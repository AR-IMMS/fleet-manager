package usecase

import (
	"context"
	"errors"
	"fmt"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// AuthorizeSupervisorSessionUseCase validates authenticated OpAMP message identity.
type AuthorizeSupervisorSessionUseCase struct{ Authorizer port.SessionAuthorizer }

// Execute validates and authorizes an OpAMP message identity.
func (s AuthorizeSupervisorSessionUseCase) Execute(
	ctx context.Context,
	principal domain.Principal,
	uid []byte,
) error {
	if s.Authorizer == nil || !principal.Valid() || len(uid) != 16 {
		return domain.ErrSessionUnauthorized
	}
	if err := s.Authorizer.BindAndAuthorize(ctx, principal, append([]byte(nil), uid...)); err != nil {
		if errors.Is(err, domain.ErrUIDConflict) || errors.Is(err, domain.ErrSessionUnauthorized) {
			return err
		}
		return fmt.Errorf("authorize Supervisor session: %w", err)
	}
	return nil
}

// IntrospectOTLPCredentialUseCase resolves a scoped OTLP credential.
type IntrospectOTLPCredentialUseCase struct{ Verifier port.OTLPVerifier }

// Execute delegates to the credential authority without caching results.
func (s IntrospectOTLPCredentialUseCase) Execute(ctx context.Context, credential string) (domain.OTLPIdentity, error) {
	if s.Verifier == nil {
		return domain.OTLPIdentity{}, port.ErrVerifierUnavailable
	}
	return s.Verifier.VerifyOTLP(ctx, credential)
}
