//go:build integration

package mongodb

import (
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
	"github.com/google/uuid"
)

func TestEnrollmentEventPublishedAtSweeperStore(t *testing.T) {
	ctx, db := newMigrationTestDatabase(t)
	store := pairingTestStore(t, ctx, db)
	lifetimes := usecase.EnrollmentLifetimes{DefaultInviteTTL: time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: time.Hour}
	create := usecase.CreateInvitationUseCase{Store: store, Lifetimes: lifetimes}
	exchange := usecase.ExchangeInvitationUseCase{Store: store, Lifetimes: lifetimes, OpAMPEndpoint: "wss://fleet.example.test/v1/opamp"}

	inv, err := create.Execute(ctx, usecase.CreateInvitationCommand{
		CorePrincipalID: "core", IdempotencyKey: "ev-key-1", ActorID: "operator", NodeID: "ev-node-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	agentID := uuid.NewString()
	result, err := exchange.Execute(ctx, usecase.ExchangeInvitationCommand{
		AttemptID:       "ev-attempt-1",
		AgentID:         agentID,
		InvitationToken: inv.Secret,
		RecoveryProof:   "ev-recovery-proof-012345678901234567890123456789",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.InvitationID != inv.InvitationID {
		t.Fatalf("expected InvitationID=%q, got %q", inv.InvitationID, result.InvitationID)
	}

	unpublished, err := store.ListUnpublishedEnrollments(ctx, 10)
	if err != nil {
		t.Fatalf("ListUnpublishedEnrollments: %v", err)
	}
	if len(unpublished) != 1 || unpublished[0].Data.FleetBindingID != result.EnrollmentID || unpublished[0].SchemaVersion != 2 {
		t.Fatalf("unexpected unpublished events: %+v", unpublished)
	}

	now := time.Now().UTC()
	if err := store.MarkEnrollmentEventPublished(ctx, result.EnrollmentID, now); err != nil {
		t.Fatalf("MarkEnrollmentEventPublished: %v", err)
	}
	// Idempotent second mark must also succeed.
	if err := store.MarkEnrollmentEventPublished(ctx, result.EnrollmentID, now); err != nil {
		t.Fatalf("second MarkEnrollmentEventPublished: %v", err)
	}

	after, err := store.ListUnpublishedEnrollments(ctx, 10)
	if err != nil {
		t.Fatalf("ListUnpublishedEnrollments after mark: %v", err)
	}
	if len(after) != 0 {
		t.Fatalf("expected 0 unpublished events after mark, got %+v", after)
	}

	page, err := store.ListInstallations(ctx, port.InstallationListQuery{Limit: 1, NodeID: "ev-node-1", Status: "ACTIVE"})
	if err != nil || len(page.Items) != 1 || page.Items[0].EnrollmentID != result.EnrollmentID {
		t.Fatalf("canonical list mismatch: %v %+v", err, page)
	}
}
