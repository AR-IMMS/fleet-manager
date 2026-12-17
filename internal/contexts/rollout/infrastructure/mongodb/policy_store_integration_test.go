//go:build integration

package mongodb

import (
	"errors"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestPolicyStoreCRUDAndPolicyAssignments(t *testing.T) {
	ctx, db := newRolloutTestDatabase(t)

	if err := InitializeSchema(ctx, db); err != nil {
		t.Fatalf("InitializeSchema failed: %v", err)
	}

	assignStore, err := NewMongoAssignmentStore(db)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	polAssign := domain.Assignment{
		AgentID:           "11111111-1111-4111-8111-111111111111",
		EnrollmentID:      "22222222-2222-4222-8222-222222222222",
		ManagedBy:         domain.ManagedByPolicy,
		OwnerID:           "33333333-3333-4333-8333-333333333333",
		DesiredRevisionID: "44444444-4444-4444-8444-444444444444",
		DesiredHash:       "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		State:             domain.AssignmentStatePending,
		UpdatedBy:         "drift-reconciler",
		UpdatedAt:         now,
	}
	if err := assignStore.Upsert(ctx, polAssign); err != nil {
		t.Fatalf("upsert PENDING policy assignment failed: %v", err)
	}
	policyAssignments, err := assignStore.ListPolicyManaged(ctx)
	if err != nil || len(policyAssignments) != 1 || policyAssignments[0].State != domain.AssignmentStatePending {
		t.Fatalf("unexpected ListPolicyManaged: %+v err=%v", policyAssignments, err)
	}

	policyStore, err := NewMongoPolicyStore(db)
	if err != nil {
		t.Fatal(err)
	}
	p1, err := domain.NewPolicy("55555555-5555-4555-8555-555555555551", "prod-linux", map[string]string{"os": "linux", "env": "prod"}, "44444444-4444-4444-8444-444444444444", true, "admin-1", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := policyStore.Create(ctx, p1); err != nil {
		t.Fatalf("create p1: %v", err)
	}
	// Duplicate name -> ErrPolicyNameConflict.
	pDup, _ := domain.NewPolicy("55555555-5555-4555-8555-555555555552", "prod-linux", map[string]string{"os": "linux"}, "44444444-4444-4444-8444-444444444444", true, "admin-1", now)
	if err := policyStore.Create(ctx, pDup); !errors.Is(err, domain.ErrPolicyNameConflict) {
		t.Fatalf("expected ErrPolicyNameConflict, got %v", err)
	}

	// Verify empty selector without selector_cel is rejected by domain constructor,
	// while CEL-only policy with priority persists and round-trips through MongoDB.
	if _, err := domain.NewPolicy("55555555-5555-4555-8555-555555555559", "bad-empty", nil, p1.DesiredRevisionID, true, "a", now); err == nil {
		t.Fatal("expected domain.NewPolicy to reject empty selector without CEL")
	}
	pCEL, err := domain.NewPolicyWithOptions(
		"55555555-5555-4555-8555-555555555553",
		"cel-edge",
		nil,
		"os == 'linux' && arch == 'arm64'",
		50,
		p1.DesiredRevisionID,
		true,
		"admin-1",
		now,
	)
	if err != nil {
		t.Fatalf("NewPolicyWithOptions: %v", err)
	}
	if err := policyStore.Create(ctx, pCEL); err != nil {
		t.Fatalf("create pCEL: %v", err)
	}
	gotCEL, err := policyStore.GetByID(ctx, pCEL.PolicyID)
	if err != nil || gotCEL.SelectorCEL != pCEL.SelectorCEL || gotCEL.Priority != 50 {
		t.Fatalf("unexpected CEL policy round-trip: %+v err=%v", gotCEL, err)
	}

	page, err := policyStore.List(ctx, port.PolicyListQuery{Limit: 10, HasEnabled: true, Enabled: true})
	if err != nil || len(page.Items) != 2 {
		t.Fatalf("unexpected List page: %+v err=%v", page, err)
	}
	// Avoid unused import warnings if bson is no longer needed; keep test compiling cleanly.
	_ = bson.M{}
}
