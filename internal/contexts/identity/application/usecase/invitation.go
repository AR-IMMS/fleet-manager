package usecase

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// CreateInvitationCommand contains Core's stable idempotency and target inputs.
// TargetAgentID is optional: when empty, the invitation authorizes a new Agent ID
// or a previously revoked Agent re-enrolling on the same Node; when set, it
// restricts re-enrollment strictly to that exact inactive existing Agent on its previous Node.
type CreateInvitationCommand struct {
	CorePrincipalID string
	IdempotencyKey  string
	ActorID         string
	NodeID          string
	TargetAgentID   string
	RequestedTTL    time.Duration
}

// InvitationResult is the canonical response for a pending invitation operation.
type InvitationResult struct {
	InvitationID string
	NodeID       string
	Secret       string
	Status       domain.EnrollmentInvitationStatus
	ExpiresAt    time.Time
	Replayed     bool
}

func fingerprint(command CreateInvitationCommand, ttl time.Duration) string {
	value := strings.Join([]string{
		command.CorePrincipalID,
		"CREATE_INVITATION",
		command.NodeID,
		command.TargetAgentID,
		ttl.String(),
	}, "\x00")
	return digest(value)
}

// CreateInvitationUseCase coordinates invitation creation.
type CreateInvitationUseCase struct {
	Store               port.EnrollmentStore
	Lifetimes           EnrollmentLifetimes
	Entropy             io.Reader
	Now                 func() time.Time
	OnInvitationChanged func(ctx context.Context, evt domain.InvitationChangedEvent)
}

// Execute creates or idempotently replays one preapproved invitation.
func (s CreateInvitationUseCase) Execute(
	ctx context.Context,
	command CreateInvitationCommand,
) (InvitationResult, error) {
	if err := s.Lifetimes.validate(s.Store != nil); err != nil {
		return InvitationResult{}, err
	}
	if ctx == nil {
		return InvitationResult{}, fmt.Errorf("enrollment request context is required")
	}
	for name, value := range map[string]string{
		"Core principal ID": command.CorePrincipalID,
		"idempotency key":   command.IdempotencyKey,
		"actor ID":          command.ActorID,
		"Node ID":           command.NodeID,
	} {
		if value == "" || strings.TrimSpace(value) != value {
			return InvitationResult{}, fmt.Errorf("enrollment %s is invalid", name)
		}
	}
	var targetAgentID domain.AgentID
	if command.TargetAgentID != "" {
		parsedTarget, err := domain.ParseAgentID(command.TargetAgentID)
		if err != nil {
			return InvitationResult{}, fmt.Errorf("enrollment target Agent ID is invalid: %w", err)
		}
		targetAgentID = parsedTarget
	}

	ttl := command.RequestedTTL
	if ttl == 0 {
		ttl = s.Lifetimes.DefaultInviteTTL
	}
	if ttl < time.Minute || ttl > s.Lifetimes.MaximumInviteTTL {
		return InvitationResult{}, fmt.Errorf("requested invitation lifetime is outside the allowed range")
	}

	invitationID, err := randomSecret(entropy(s.Entropy), 18)
	if err != nil {
		return InvitationResult{}, fmt.Errorf("generate enrollment invitation ID: %w", err)
	}
	secret, err := randomSecret(entropy(s.Entropy), 32)
	if err != nil {
		return InvitationResult{}, fmt.Errorf("generate enrollment invitation secret: %w", err)
	}
	invitation := domain.EnrollmentInvitation{
		CorePrincipalID: command.CorePrincipalID,
		IdempotencyHash: digest(command.CorePrincipalID + "\x00" + command.IdempotencyKey),
		Fingerprint:     fingerprint(command, ttl),
		ActorID:         command.ActorID,
		NodeID:          command.NodeID,
		TargetAgentID:   targetAgentID,
		InvitationID:    invitationID,
		Secret:          secret,
		Status:          domain.InvitationPending,
		ExpiresAt:       now(s.Now).Add(ttl),
	}
	canonical, err := s.Store.CreateInvitation(ctx, invitation)
	if err != nil {
		return InvitationResult{}, err
	}
	if !canonical.Replayed && s.OnInvitationChanged != nil {
		s.OnInvitationChanged(ctx, domain.InvitationChangedEvent{
			InvitationID: canonical.InvitationID,
			NodeID:       canonical.NodeID,
			Status:       canonical.Status,
			OccurredAt:   now(s.Now),
		})
	}
	return InvitationResult{
		InvitationID: canonical.InvitationID,
		NodeID:       canonical.NodeID,
		Secret:       canonical.Secret,
		Status:       canonical.Status,
		ExpiresAt:    canonical.ExpiresAt,
		Replayed:     canonical.Replayed,
	}, nil
}

// CancelInvitationUseCase coordinates invitation cancellation.
type CancelInvitationUseCase struct {
	Store               port.EnrollmentStore
	Lifetimes           EnrollmentLifetimes
	Now                 func() time.Time
	OnInvitationChanged func(ctx context.Context, evt domain.InvitationChangedEvent)
}

// Execute invalidates a pending invitation. Redeemed invitations are
// not credentials and must be revoked through the credential lifecycle.
func (s CancelInvitationUseCase) Execute(ctx context.Context, invitationID string) error {
	if err := s.Lifetimes.validate(s.Store != nil); err != nil {
		return err
	}
	if ctx == nil || validateEnrollmentInput(invitationID, "invitation ID") != nil {
		return fmt.Errorf("enrollment invitation ID is invalid")
	}
	cancelled, err := s.Store.CancelInvitation(ctx, invitationID)
	if err != nil {
		return err
	}
	if cancelled.Changed && s.OnInvitationChanged != nil {
		s.OnInvitationChanged(ctx, domain.InvitationChangedEvent{
			InvitationID: cancelled.InvitationID,
			NodeID:       cancelled.NodeID,
			Status:       cancelled.Status,
			OccurredAt:   now(s.Now),
		})
	}
	return nil
}
