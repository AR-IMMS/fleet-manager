package usecase

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

func TestCreateInvitationReplaysSecretForIdenticalOperation(t *testing.T) {
	store := &memoryEnrollmentStore{invitations: make(map[string]domain.EnrollmentInvitation)}
	createUseCase := CreateInvitationUseCase{
		Store:     store,
		Lifetimes: EnrollmentLifetimes{DefaultInviteTTL: 10 * time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: 24 * time.Hour},
		Entropy:   bytes.NewReader(bytes.Repeat([]byte{0x5a}, 256)), Now: func() time.Time { return time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC) },
	}
	command := CreateInvitationCommand{
		OperationID:     "operation-1",
		CorePrincipalID: "fleet-core-service",
		IdempotencyKey:  "idempotency-1", // gitleaks:allow - synthetic test fixture
		ActorID:         "core-user-1",
		NodeID:          "node-1",
		RequestedTTL:    5 * time.Minute,
	}

	first, err := createUseCase.Execute(context.Background(), command)
	if err != nil {
		t.Fatalf("create invitation: %v", err)
	}
	second, err := createUseCase.Execute(context.Background(), command)
	if err != nil {
		t.Fatalf("replay invitation: %v", err)
	}
	if first.InvitationID == "" || first.Secret == "" {
		t.Fatal("created invitation must include its ID and one-time secret")
	}
	if second.InvitationID != first.InvitationID || second.Secret != first.Secret {
		t.Fatal("same operation and request must replay the original invitation result")
	}
	if first.Replayed || !second.Replayed {
		t.Fatalf("replay state should distinguish create from retry: first=%v second=%v", first.Replayed, second.Replayed)
	}
	if first.ExpiresAt != second.ExpiresAt {
		t.Fatal("replayed invitation must preserve its original expiry")
	}
}

func TestCreateInvitationRejectsChangedRequestForSameOperation(t *testing.T) {
	store := &memoryEnrollmentStore{invitations: make(map[string]domain.EnrollmentInvitation)}
	createUseCase := CreateInvitationUseCase{
		Store:     store,
		Lifetimes: EnrollmentLifetimes{DefaultInviteTTL: 10 * time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: 24 * time.Hour},
		Entropy:   bytes.NewReader(bytes.Repeat([]byte{0x33}, 256)), Now: time.Now,
	}
	command := CreateInvitationCommand{
		OperationID: "operation-2", CorePrincipalID: "fleet-core-service", IdempotencyKey: "idempotency-2", // gitleaks:allow - synthetic test fixture
		ActorID: "core-user-1", NodeID: "node-1", RequestedTTL: 5 * time.Minute,
	}
	if _, err := createUseCase.Execute(context.Background(), command); err != nil {
		t.Fatalf("create initial invitation: %v", err)
	}
	command.NodeID = "node-2"
	if _, err := createUseCase.Execute(context.Background(), command); !errors.Is(err, domain.ErrEnrollmentConflict) {
		t.Fatalf("changed request should conflict, got %v", err)
	}
}

func TestCreateInvitationRejectsLifetimeBelowContractMinimum(t *testing.T) {
	store := &memoryEnrollmentStore{invitations: make(map[string]domain.EnrollmentInvitation)}
	createUseCase := CreateInvitationUseCase{
		Store:     store,
		Lifetimes: EnrollmentLifetimes{DefaultInviteTTL: 10 * time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: 24 * time.Hour},
	}
	if _, err := createUseCase.Execute(context.Background(), CreateInvitationCommand{
		OperationID: "operation-short-ttl", CorePrincipalID: "fleet-core-service", IdempotencyKey: "idempotency-short-ttl",
		ActorID: "core-user", NodeID: "node-short-ttl", RequestedTTL: time.Second * 59,
	}); err == nil {
		t.Fatal("invitation lifetime below the 60-second contract minimum should fail")
	}
}

func TestCreateInvitationSupportsTargetedAgentAndBindsFingerprint(t *testing.T) {
	store := &memoryEnrollmentStore{invitations: make(map[string]domain.EnrollmentInvitation)}
	createUseCase := CreateInvitationUseCase{
		Store:     store,
		Lifetimes: EnrollmentLifetimes{DefaultInviteTTL: 10 * time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: 24 * time.Hour},
		Entropy:   bytes.NewReader(bytes.Repeat([]byte{0x44}, 256)), Now: time.Now,
	}
	target := "bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5"
	if _, err := createUseCase.Execute(context.Background(), CreateInvitationCommand{
		OperationID: "op-bad-target", CorePrincipalID: "fleet-core-service", IdempotencyKey: "idem-bad-target",
		ActorID: "core-user", NodeID: "node-1", TargetAgentID: "not-a-uuid",
	}); !errors.Is(err, domain.ErrInvalidAgentID) {
		t.Fatalf("invalid target_agent_id must be rejected with ErrInvalidAgentID, got %v", err)
	}
	cmd := CreateInvitationCommand{
		OperationID: "op-target", CorePrincipalID: "fleet-core-service", IdempotencyKey: "idem-target",
		ActorID: "core-user", NodeID: "node-1", TargetAgentID: target, RequestedTTL: 5 * time.Minute,
	}
	if _, err := createUseCase.Execute(context.Background(), cmd); err != nil {
		t.Fatalf("targeted invitation failed: %v", err)
	}
	cmd.TargetAgentID = "11111111-2222-4333-8444-555555555555"
	if _, err := createUseCase.Execute(context.Background(), cmd); !errors.Is(err, domain.ErrEnrollmentConflict) {
		t.Fatalf("changed target_agent_id for same operation must conflict, got %v", err)
	}
}
