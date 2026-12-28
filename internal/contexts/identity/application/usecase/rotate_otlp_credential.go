package usecase

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

const defaultOTLPTTL = 90 * 24 * time.Hour

// RotateOTLPCredentialUseCase authenticates an active OpAMP bearer token and
// rotates the agent's otlp.write credential for the same enrollment generation.
type RotateOTLPCredentialUseCase struct {
	Verifier  port.IdentityVerifier
	Rotator   port.OTLPCredentialRotator
	Audit     func(ctx context.Context, action, resourceType, resourceID string, details map[string]string)
	OnRotated func(ctx context.Context, agentID string)
	Now       func() time.Time
	Entropy   io.Reader
	TTL       time.Duration
}

// Execute verifies the caller's OpAMP token and issues a replacement OTLP credential.
func (u RotateOTLPCredentialUseCase) Execute(ctx context.Context, opampBearer, expectedAgentID string) (domain.OTLPCredential, error) {
	if ctx == nil || u.Verifier == nil || u.Rotator == nil {
		return domain.OTLPCredential{}, domain.ErrIdentityUnavailable
	}
	if strings.TrimSpace(opampBearer) == "" {
		return domain.OTLPCredential{}, domain.ErrCredentialRejected
	}
	principal, err := u.Verifier.Verify(ctx, opampBearer)
	if err != nil {
		return domain.OTLPCredential{}, err
	}
	if strings.TrimSpace(expectedAgentID) != "" && principal.AgentID().String() != strings.TrimSpace(expectedAgentID) {
		return domain.OTLPCredential{}, domain.ErrCredentialRejected
	}
	rnd := entropy(u.Entropy)
	credID, err := randomSecret(rnd, 18)
	if err != nil {
		return domain.OTLPCredential{}, fmt.Errorf("generate rotated OTLP credential ID: %w", err)
	}
	token, err := randomSecret(rnd, 32)
	if err != nil {
		return domain.OTLPCredential{}, fmt.Errorf("generate rotated OTLP token: %w", err)
	}
	issuedAt := now(u.Now)
	ttl := u.TTL
	if ttl <= 0 {
		ttl = defaultOTLPTTL
	}
	expiresAt := issuedAt.Add(ttl)
	if err := u.Rotator.RotateOTLPCredential(ctx, principal.AgentID(), principal.EnrollmentID(), credID, token, issuedAt, expiresAt); err != nil {
		if errors.Is(err, domain.ErrCredentialRejected) {
			return domain.OTLPCredential{}, domain.ErrCredentialRejected
		}
		return domain.OTLPCredential{}, err
	}
	if u.OnRotated != nil {
		u.OnRotated(ctx, principal.AgentID().String())
	}
	if u.Audit != nil {
		u.Audit(ctx, "fleet.otlp.credential_rotated", "fleet.agent", principal.AgentID().String(), map[string]string{
			"credential_id": credID,
			"enrollment_id": principal.EnrollmentID(),
		})
	}
	return domain.OTLPCredential{
		ID:        credID,
		Token:     token,
		Scope:     string(domain.ScopeOTLPWrite),
		ExpiresAt: &expiresAt,
	}, nil
}
