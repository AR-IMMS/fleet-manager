package usecase

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

func TestExchangeReplayAndRecoveryReturnSameCredential(t *testing.T) {
	entropy := make([]byte, 512)
	for i := range entropy {
		entropy[i] = byte(i)
	}
	store := &memoryEnrollmentStore{
		invitations: make(map[string]domain.EnrollmentInvitation),
		attempts:    make(map[string]domain.EnrollmentAttempt),
	}
	exchangeUseCase := ExchangeInvitationUseCase{
		Store:     store,
		Lifetimes: EnrollmentLifetimes{DefaultInviteTTL: 10 * time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: 24 * time.Hour},
		Entropy:   bytes.NewReader(entropy), Now: time.Now, OpAMPEndpoint: "wss://fleet.example.test/v1/opamp",
	}
	recoverUseCase := RecoverEnrollmentUseCase{
		Store:     store,
		Lifetimes: EnrollmentLifetimes{DefaultInviteTTL: 10 * time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: 24 * time.Hour},
	}
	const agentID = "bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5"
	command := ExchangeInvitationCommand{
		AttemptID:       "attempt-1",
		AgentID:         agentID,
		InvitationToken: "invitation-secret-012345678901234567890123", // gitleaks:allow - synthetic test fixture
		RecoveryProof:   "recovery-secret-01234567890123456789012345",
	}

	first, err := exchangeUseCase.Execute(context.Background(), command)
	if err != nil {
		t.Fatalf("exchange invitation: %v", err)
	}
	second, err := exchangeUseCase.Execute(context.Background(), command)
	if err != nil {
		t.Fatalf("replay exchange: %v", err)
	}
	recovered, err := recoverUseCase.Execute(context.Background(), command.AttemptID, command.AgentID, command.RecoveryProof)
	if err != nil {
		t.Fatalf("recover exchange: %v", err)
	}
	if first.Credential == "" || first.CredentialID == "" {
		t.Fatal("exchange must return a credential and its non-secret ID")
	}
	if second.CredentialID != first.CredentialID || second.Credential != first.Credential {
		t.Fatal("same enrollment attempt must replay the original credential")
	}
	if recovered.CredentialID != first.CredentialID || recovered.Credential != first.Credential {
		t.Fatal("recovery proof must return the original credential")
	}
	if first.OTLPCredential == nil || first.OTLPCredential.ID == "" || first.OTLPCredential.Token == "" || first.OTLPCredential.Scope != "otlp.write" || first.OTLPCredential.ExpiresAt == nil || !first.OTLPCredential.ExpiresAt.After(time.Now()) {
		t.Fatal("exchange must issue an OTLP write credential")
	}
	if first.OTLPCredential.ID == first.CredentialID {
		t.Fatal("OTLP and OpAMP credential IDs must differ")
	}
	if !sameOTLPCredential(second.OTLPCredential, first.OTLPCredential) || !sameOTLPCredential(recovered.OTLPCredential, first.OTLPCredential) {
		t.Fatal("replay and recovery must return the original OTLP credential")
	}
}

func sameOTLPCredential(left, right *domain.OTLPCredential) bool {
	if left == nil || right == nil || left.ID != right.ID || left.Token != right.Token || left.Scope != right.Scope {
		return false
	}
	if left.ExpiresAt == nil || right.ExpiresAt == nil {
		return left.ExpiresAt == nil && right.ExpiresAt == nil
	}
	return left.ExpiresAt.UnixMilli() == right.ExpiresAt.UnixMilli()
}

func TestExchangeRejectsDifferentRecoveryProofForExistingAttempt(t *testing.T) {
	store := &memoryEnrollmentStore{
		invitations: make(map[string]domain.EnrollmentInvitation),
		attempts:    make(map[string]domain.EnrollmentAttempt),
	}
	exchangeUseCase := ExchangeInvitationUseCase{
		Store:     store,
		Lifetimes: EnrollmentLifetimes{DefaultInviteTTL: 10 * time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: 24 * time.Hour},
		Entropy:   bytes.NewReader(bytes.Repeat([]byte{0x25}, 512)), OpAMPEndpoint: "wss://fleet.example.test/v1/opamp",
	}
	command := ExchangeInvitationCommand{
		AttemptID: "attempt-2", AgentID: "11111111-2222-4333-8444-555555555555",
		InvitationToken: "invitation-secret-012345678901234567890123", // gitleaks:allow - synthetic test fixture
		RecoveryProof:   "recovery-secret-01234567890123456789012345",
	}
	if _, err := exchangeUseCase.Execute(context.Background(), command); err != nil {
		t.Fatalf("initial exchange: %v", err)
	}
	command.RecoveryProof = "different-recovery-secret-01234567890123456789"
	if _, err := exchangeUseCase.Execute(context.Background(), command); !errors.Is(err, domain.ErrEnrollmentConflict) {
		t.Fatalf("different proof must conflict, got %v", err)
	}
	if _, err := exchangeUseCase.Execute(context.Background(), ExchangeInvitationCommand{
		AttemptID: "attempt-invalid-agent", AgentID: "not-a-uuid",
		InvitationToken: "invitation-secret-012345678901234567890123",
		RecoveryProof:   "recovery-secret-01234567890123456789012345",
	}); !errors.Is(err, domain.ErrInvalidAgentID) {
		t.Fatalf("non-UUID Agent ID must be rejected with ErrInvalidAgentID, got %v", err)
	}
	if _, err := (RecoverEnrollmentUseCase{Store: store, Lifetimes: EnrollmentLifetimes{DefaultInviteTTL: 10 * time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: 24 * time.Hour}}).Execute(
		context.Background(), "attempt-invalid-agent", "BFBFE8C8-2BF5-4B77-86B0-29071C9CA1E5", "recovery-secret-01234567890123456789012345",
	); !errors.Is(err, domain.ErrInvalidAgentID) {
		t.Fatalf("uppercase UUID recovery must be rejected with ErrInvalidAgentID, got %v", err)
	}
}

type memoryEnrollmentStore struct {
	invitations map[string]domain.EnrollmentInvitation
	attempts    map[string]domain.EnrollmentAttempt
}

func (s *memoryEnrollmentStore) CancelInvitation(context.Context, string, string) error { return nil }

func (s *memoryEnrollmentStore) CreateInvitation(
	_ context.Context,
	invitation domain.EnrollmentInvitation,
) (domain.EnrollmentInvitation, error) {
	if current, exists := s.invitations[invitation.OperationID]; exists {
		if current.Fingerprint != invitation.Fingerprint || current.IdempotencyHash != invitation.IdempotencyHash {
			return domain.EnrollmentInvitation{}, domain.ErrEnrollmentConflict
		}
		current.Replayed = true
		return current, nil
	}
	s.invitations[invitation.OperationID] = invitation
	return invitation, nil
}

func (s *memoryEnrollmentStore) Enroll(
	_ context.Context,
	attempt domain.EnrollmentAttempt,
) (domain.EnrollmentResult, error) {
	if current, exists := s.attempts[attempt.AttemptID]; exists {
		if attempt.AgentID != current.AgentID ||
			attempt.InvitationTokenHash != current.InvitationTokenHash ||
			attempt.RecoveryProofHash != current.RecoveryProofHash {
			return domain.EnrollmentResult{}, domain.ErrEnrollmentConflict
		}
		return current.Result, nil
	}
	s.attempts[attempt.AttemptID] = attempt
	return attempt.Result, nil
}

func (s *memoryEnrollmentStore) Recover(
	_ context.Context,
	attemptID, agentID, recoveryProofHash string,
) (domain.EnrollmentResult, error) {
	attempt, exists := s.attempts[attemptID]
	if !exists || attempt.AgentID != agentID || attempt.RecoveryProofHash != recoveryProofHash {
		return domain.EnrollmentResult{}, domain.ErrEnrollmentRecoveryRejected
	}
	return attempt.Result, nil
}

func (s *memoryEnrollmentStore) CloseGate(_ context.Context, nodeID, operationID string) (port.EnrollmentGateTransition, error) {
	return port.EnrollmentGateTransition{NodeID: nodeID, OperationID: operationID, Version: 1, PreviousState: domain.EnrollmentGateOpen}, nil
}
func (s *memoryEnrollmentStore) CompleteGate(context.Context, string, string, int64, domain.EnrollmentGateStatus) error {
	return nil
}

func (*memoryEnrollmentStore) GetStatus(_ context.Context, operationID string) (domain.EnrollmentStatusSummary, error) {
	return domain.EnrollmentStatusSummary{OperationID: operationID, Status: string(domain.InvitationPending)}, nil
}

func (*memoryEnrollmentStore) GetInstallationByAgentID(_ context.Context, agentID string) (domain.EnrollmentInstallation, error) {
	return domain.EnrollmentInstallation{InstallationID: agentID, NodeID: "node-1", Status: "ACTIVE"}, nil
}

func (*memoryEnrollmentStore) GetActiveInstallationByNode(_ context.Context, nodeID string) (domain.EnrollmentInstallation, error) {
	return domain.EnrollmentInstallation{InstallationID: "bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5", NodeID: nodeID, Status: "ACTIVE"}, nil
}
