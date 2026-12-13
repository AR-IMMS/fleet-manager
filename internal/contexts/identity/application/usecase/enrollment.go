package usecase

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// ExchangeInvitationCommand contains the Agent's stable attempt and recovery proof.
type ExchangeInvitationCommand struct {
	AttemptID       string
	AgentID         string
	InvitationToken string
	RecoveryProof   string
}

func validateOpAMPEndpoint(value string) error {
	endpoint, err := url.Parse(value)
	if err != nil || !strings.EqualFold(endpoint.Scheme, "wss") || endpoint.Hostname() == "" ||
		endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return fmt.Errorf("fleet OpAMP endpoint must be a WSS URL")
	}
	return nil
}

// ExchangeInvitationUseCase coordinates invitation exchange.
type ExchangeInvitationUseCase struct {
	Store            port.EnrollmentStore
	Lifetimes        EnrollmentLifetimes
	Entropy          io.Reader
	Now              func() time.Time
	OpAMPEndpoint    string
	EnrolledObserver port.AgentEnrolledObserver
	EventPublisher   port.EnrollmentEventPublisher
	EventStore       port.EnrollmentEventStore
}

// Execute validates an invitation and returns one generated credential pair. The
// store atomically redeems the invitation, persists Agent/Enrollment/Credentials,
// and retains an encrypted replay result.
func (s ExchangeInvitationUseCase) Execute(
	ctx context.Context,
	command ExchangeInvitationCommand,
) (domain.EnrollmentResult, error) {
	if err := s.Lifetimes.validate(s.Store != nil); err != nil {
		return domain.EnrollmentResult{}, err
	}
	if ctx == nil {
		return domain.EnrollmentResult{}, fmt.Errorf("enrollment request context is required")
	}
	if err := validateEnrollmentInput(command.AttemptID, "attempt ID"); err != nil {
		return domain.EnrollmentResult{}, err
	}
	agentID, err := domain.ParseAgentID(command.AgentID)
	if err != nil {
		return domain.EnrollmentResult{}, fmt.Errorf("enrollment Agent ID is invalid: %w", err)
	}
	if len(command.InvitationToken) < 32 || strings.TrimSpace(command.InvitationToken) != command.InvitationToken {
		return domain.EnrollmentResult{}, fmt.Errorf("invitation secret is invalid")
	}
	if len(command.RecoveryProof) < 32 || strings.TrimSpace(command.RecoveryProof) != command.RecoveryProof {
		return domain.EnrollmentResult{}, fmt.Errorf("enrollment recovery proof is invalid")
	}
	if err := validateOpAMPEndpoint(s.OpAMPEndpoint); err != nil {
		return domain.EnrollmentResult{}, err
	}

	enrollmentID, err := newUUIDv4(entropy(s.Entropy))
	if err != nil {
		return domain.EnrollmentResult{}, fmt.Errorf("generate enrollment ID: %w", err)
	}
	credentialID, err := randomSecret(entropy(s.Entropy), 18)
	if err != nil {
		return domain.EnrollmentResult{}, fmt.Errorf("generate credential ID: %w", err)
	}
	credential, err := randomSecret(entropy(s.Entropy), 32)
	if err != nil {
		return domain.EnrollmentResult{}, fmt.Errorf("generate enrollment credential: %w", err)
	}
	otlpCredentialID, err := randomSecret(entropy(s.Entropy), 18)
	if err != nil {
		return domain.EnrollmentResult{}, fmt.Errorf("generate OTLP credential ID: %w", err)
	}
	otlpCredential, err := randomSecret(entropy(s.Entropy), 32)
	if err != nil {
		return domain.EnrollmentResult{}, fmt.Errorf("generate OTLP credential: %w", err)
	}
	otlpExpiry := now(s.Now).Add(90 * 24 * time.Hour)
	attempt := domain.EnrollmentAttempt{
		AttemptID:           command.AttemptID,
		AgentID:             agentID.String(),
		EnrollmentID:        enrollmentID,
		InvitationTokenHash: digest(command.InvitationToken),
		RecoveryProofHash:   digest(command.RecoveryProof),
		RecoveryUntil:       now(s.Now).Add(s.Lifetimes.RecoveryTTL),
		Result: domain.EnrollmentResult{
			AgentID:        agentID.String(),
			EnrollmentID:   enrollmentID,
			CredentialID:   credentialID,
			Credential:     credential,
			OpAMPEndpoint:  s.OpAMPEndpoint,
			OTLPCredential: &domain.OTLPCredential{ID: otlpCredentialID, Token: otlpCredential, Scope: "otlp.write", ExpiresAt: &otlpExpiry},
		},
	}
	res, err := s.Store.Enroll(ctx, attempt)
	if err != nil {
		return domain.EnrollmentResult{}, err
	}
	enrolledAt := now(s.Now)
	if s.EventPublisher != nil && res.InvitationID != "" {
		ev := domain.EnrollmentCompleted{
			EventID:       "enrollment:" + res.InvitationID,
			EventType:     "fleet.enrollment.completed",
			SchemaVersion: 2,
			OccurredAt:    enrolledAt,
			Data: domain.EnrollmentCompletedData{
				OperationID:    res.InvitationID,
				InvitationID:   res.InvitationID,
				InstallationID: res.AgentID,
				NodeID:         res.NodeID,
				FleetBindingID: res.EnrollmentID,
			},
		}
		if pubErr := s.EventPublisher.Publish(ctx, ev); pubErr == nil && s.EventStore != nil {
			_ = s.EventStore.MarkEnrollmentEventPublished(ctx, res.EnrollmentID, enrolledAt)
		}
	}
	if s.EnrolledObserver != nil {
		s.EnrolledObserver.OnAgentEnrolled(ctx, port.AgentEnrolledEvent{
			AgentID:      agentID,
			EnrollmentID: res.EnrollmentID,
			NodeID:       res.NodeID,
			EnrolledAt:   enrolledAt,
		})
	}
	return res, nil
}

// RecoverEnrollmentUseCase coordinates enrollment recovery.
type RecoverEnrollmentUseCase struct {
	Store     port.EnrollmentStore
	Lifetimes EnrollmentLifetimes
}

// Execute returns the same enrollment result only when the attempt, Agent,
// and high-entropy recovery proof all match the persisted exchange.
func (s RecoverEnrollmentUseCase) Execute(
	ctx context.Context,
	attemptID, agentIDRaw, recoveryProof string,
) (domain.EnrollmentResult, error) {
	if err := s.Lifetimes.validate(s.Store != nil); err != nil {
		return domain.EnrollmentResult{}, err
	}
	if ctx == nil {
		return domain.EnrollmentResult{}, fmt.Errorf("enrollment request context is required")
	}
	if err := validateEnrollmentInput(attemptID, "attempt ID"); err != nil {
		return domain.EnrollmentResult{}, err
	}
	agentID, err := domain.ParseAgentID(agentIDRaw)
	if err != nil {
		return domain.EnrollmentResult{}, fmt.Errorf("enrollment Agent ID is invalid: %w", err)
	}
	if len(recoveryProof) < 32 || strings.TrimSpace(recoveryProof) != recoveryProof {
		return domain.EnrollmentResult{}, domain.ErrEnrollmentRecoveryRejected
	}
	return s.Store.Recover(ctx, attemptID, agentID.String(), digest(recoveryProof))
}
