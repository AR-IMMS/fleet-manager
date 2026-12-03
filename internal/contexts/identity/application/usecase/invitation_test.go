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
	_, err := createUseCase.Execute(context.Background(), CreateInvitationCommand{
		OperationID: "operation-short-ttl", CorePrincipalID: "fleet-core-service", IdempotencyKey: "idempotency-short-ttl",
		ActorID: "core-user", NodeID: "node-short-ttl", RequestedTTL: time.Second * 59,
	})
	if err == nil {
		t.Fatal("invitation lifetime below the 60-second contract minimum should fail")
	}
}
