//go:build integration

package mongodb

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
	platformmongo "github.com/AR-IMMS/fleet-manager/internal/platform/mongodb"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestMongoDeploymentStoreSchemaConcurrentUpdateAndPendingOffline(t *testing.T) {
	ctx, db := newRolloutTestDatabase(t)

	if err := InitializeSchema(ctx, db); err != nil {
		t.Fatalf("InitializeSchema failed: %v", err)
	}
	store, err := NewMongoDeploymentStore(db)
	if err != nil {
		t.Fatalf("NewMongoDeploymentStore failed: %v", err)
	}

	var agentIDs []string
	for i := 1; i <= 8; i++ {
		agentIDs = append(agentIDs, fmt.Sprintf("11111111-1111-4111-8111-11111111110%d", i))
	}
	revID := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	revHash := strings.Repeat("a", 64)
	depID := "dddddddd-dddd-4ddd-8ddd-ddddddddddd1"
	now := time.Now().UTC()

	dep, err := domain.NewDeployment(depID, "mongo-idem-1", domain.RevisionTarget{RevisionID: revID, SHA256: revHash}, agentIDs, false, "ops-1", now)
	if err != nil {
		t.Fatal(err)
	}
	stored, dedup, err := store.CreateOrGetByIdempotencyKey(ctx, dep)
	if err != nil || dedup || stored.DeploymentID != depID {
		t.Fatalf("CreateOrGet #1 failed: dedup=%v err=%v", dedup, err)
	}
	_, dedup2, err := store.CreateOrGetByIdempotencyKey(ctx, dep)
	if err != nil || !dedup2 {
		t.Fatalf("CreateOrGet #2 expected dedup=true, got %v err=%v", dedup2, err)
	}

	conflictDep, _ := domain.NewDeployment("dddddddd-dddd-4ddd-8ddd-ddddddddddd2", "mongo-idem-1", domain.RevisionTarget{RevisionID: revID, SHA256: revHash}, agentIDs[:1], true, "ops-1", now)
	if _, _, err := store.CreateOrGetByIdempotencyKey(ctx, conflictDep); !errors.Is(err, domain.ErrIdempotencyConflict) {
		t.Fatalf("expected ErrIdempotencyConflict, got %v", err)
	}

	// Simulate 8 parallel workers finishing simultaneously (optimistic CAS loop).
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i, agentID := range agentIDs {
		wg.Add(1)
		go func(idx int, id string) {
			defer wg.Done()
			st := domain.TargetStateDispatched
			if idx == 7 {
				st = domain.TargetStateSkipped
			}
			_, updated, uErr := store.UpdateTarget(ctx, depID, id, port.DeploymentTargetUpdate{
				State:      st,
				ManagedBy:  domain.ManagedByManual,
				SkipReason: domain.SkipReasonOwnedByManual,
				UpdatedAt:  now.Add(time.Duration(idx+1) * time.Millisecond),
			})
			if uErr != nil || !updated {
				errs <- fmt.Errorf("agent %s update failed updated=%v err=%v", id, updated, uErr)
			}
		}(i, agentID)
	}
	wg.Wait()
	close(errs)
	for uErr := range errs {
		t.Fatal(uErr)
	}

	got, err := store.GetByID(ctx, depID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Summary.Dispatched != 7 || got.Summary.Skipped != 1 || got.Summary.Queued != 0 {
		t.Fatalf("expected concurrent CAS summary 7 dispatched + 1 skipped, got %+v status=%s", got.Summary, got.Status)
	}
}

func TestMongoDeploymentStoreHighConcurrency200TargetsZeroContention(t *testing.T) {
	ctx, db := newRolloutTestDatabase(t)
	if err := InitializeSchema(ctx, db); err != nil {
		t.Fatalf("InitializeSchema failed: %v", err)
	}
	store, err := NewMongoDeploymentStore(db)
	if err != nil {
		t.Fatalf("NewMongoDeploymentStore failed: %v", err)
	}

	const total = 200
	agentIDs := make([]string, 0, total)
	for i := 0; i < total; i++ {
		agentIDs = append(agentIDs, fmt.Sprintf("22222222-2222-4222-8222-%012d", i+1))
	}
	revID := "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	revHash := strings.Repeat("b", 64)
	depID := "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeee1"
	now := time.Now().UTC()

	dep, err := domain.NewDeployment(depID, "mongo-idem-200", domain.RevisionTarget{RevisionID: revID, SHA256: revHash}, agentIDs, false, "ops-1", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.CreateOrGetByIdempotencyKey(ctx, dep); err != nil {
		t.Fatalf("create 200-target deployment: %v", err)
	}

	jobs := make(chan int, total)
	for i := 0; i < total; i++ {
		jobs <- i
	}
	close(jobs)

	var wg sync.WaitGroup
	errs := make(chan error, total)
	for w := 0; w < 16; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				st := domain.TargetStateDispatched
				skip := ""
				if idx%10 == 0 {
					st = domain.TargetStateSkipped
					skip = domain.SkipReasonOwnedByManual
				}
				_, updated, uErr := store.UpdateTarget(ctx, depID, agentIDs[idx], port.DeploymentTargetUpdate{
					OnlyIfCurrentState: domain.TargetStateQueued,
					State:              st,
					ManagedBy:          domain.ManagedByManual,
					SkipReason:         skip,
					UpdatedAt:          now.Add(time.Duration(idx+1) * time.Millisecond),
				})
				if uErr != nil || !updated {
					errs <- fmt.Errorf("target %d failed updated=%v err=%v", idx, updated, uErr)
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for uErr := range errs {
		t.Fatal(uErr)
	}

	got, err := store.GetByID(ctx, depID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Summary.Total != 200 || got.Summary.Dispatched != 180 || got.Summary.Skipped != 20 || got.Summary.Queued != 0 {
		t.Fatalf("unexpected 200-target summary: %+v", got.Summary)
	}
	if got.Status != domain.DeploymentStatusCompletedWithFailures {
		t.Fatalf("expected COMPLETED_WITH_FAILURES, got %s", got.Status)
	}
}

func TestMongoDeploymentStoreCollModMigrationAndCancel(t *testing.T) {
	ctx, db := newRolloutTestDatabase(t)

	// Start from the legacy fleet_deployments validator without CANCELLED.
	legacyValidator := deploymentCollectionValidator()
	legacySchema := legacyValidator["$jsonSchema"].(bson.M)
	legacyProps := legacySchema["properties"].(bson.M)
	legacyProps["status"] = bson.M{
		"bsonType": "string",
		"enum":     bson.A{"IN_PROGRESS", "COMPLETED", "COMPLETED_WITH_FAILURES", "SCHEDULED", "PAUSED", "ROLLED_BACK"},
	}
	if err := platformmongo.EnsureValidatedCollection(ctx, db, deploymentsCollectionName, legacyValidator, false); err != nil {
		t.Fatalf("seed legacy deployments validator: %v", err)
	}

	// Verify the pre-migration validator rejects CANCELLED documents.
	now := time.Now().UTC().Truncate(time.Millisecond)
	revID := "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	revHash := strings.Repeat("c", 64)
	if _, err := db.Collection(deploymentsCollectionName).InsertOne(ctx, bson.M{
		"_id":             "ffffffff-ffff-4fff-8fff-fffffffffff0",
		"idempotency_key": "legacy-rejected-cancel",
		"request_hash":    revHash,
		"revision_id":     revID,
		"revision_hash":   revHash,
		"force_override":  false,
		"status":          string(domain.DeploymentStatusCancelled),
		"summary": bson.M{
			"total":      int32(1),
			"queued":     int32(0),
			"dispatched": int32(0),
			"skipped":    int32(1),
		},
		"created_by": "ops-1",
		"created_at": now,
		"updated_at": now,
	}); err == nil {
		t.Fatal("expected pre-migration validator to reject CANCELLED status")
	}

	// InitializeSchema must reconcile fleet_deployments via collMod and record migration metadata.
	if err := InitializeSchema(ctx, db); err != nil {
		t.Fatalf("InitializeSchema collMod migration failed: %v", err)
	}
	migCount, err := db.Collection("fleet_schema_migrations").CountDocuments(ctx, bson.M{"_id": deploymentsCollectionName})
	if err != nil || migCount != 1 {
		t.Fatalf("expected fleet_schema_migrations record for %s, got count=%d err=%v", deploymentsCollectionName, migCount, err)
	}

	store, err := NewMongoDeploymentStore(db)
	if err != nil {
		t.Fatalf("NewMongoDeploymentStore failed: %v", err)
	}

	agentIDs := []string{
		"33333333-3333-4333-8333-000000000001",
		"33333333-3333-4333-8333-000000000002",
		"33333333-3333-4333-8333-000000000003",
	}
	depID := "ffffffff-ffff-4fff-8fff-fffffffffff1"
	dep, err := domain.NewDeployment(depID, "mongo-cancel-idem-1", domain.RevisionTarget{RevisionID: revID, SHA256: revHash}, agentIDs, false, "ops-1", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.CreateOrGetByIdempotencyKey(ctx, dep); err != nil {
		t.Fatalf("create deployment failed: %v", err)
	}

	if _, updated, err := store.UpdateTarget(ctx, depID, agentIDs[0], port.DeploymentTargetUpdate{
		State:     domain.TargetStateDispatched,
		ManagedBy: domain.ManagedByManual,
		UpdatedAt: now.Add(10 * time.Second),
	}); err != nil || !updated {
		t.Fatalf("dispatch target 0 failed: updated=%v err=%v", updated, err)
	}

	cancelled, err := store.CancelDeployment(ctx, depID, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("CancelDeployment failed after migration: %v", err)
	}
	if cancelled.Status != domain.DeploymentStatusCancelled {
		t.Fatalf("expected CANCELLED from CancelDeployment, got %s", cancelled.Status)
	}

	got, err := store.GetByID(ctx, depID)
	if err != nil {
		t.Fatalf("GetByID failed: %v", err)
	}
	if got.Status != domain.DeploymentStatusCancelled {
		t.Fatalf("expected persisted CANCELLED status, got %s", got.Status)
	}
	if got.Summary.Total != 3 || got.Summary.Dispatched != 1 || got.Summary.Queued != 0 || got.Summary.Skipped != 2 {
		t.Fatalf("unexpected cancelled summary: %+v", got.Summary)
	}

	targetsByAgent := make(map[string]domain.DeploymentTarget, len(got.Targets))
	for _, target := range got.Targets {
		targetsByAgent[target.AgentID] = target
	}
	if targetsByAgent[agentIDs[0]].State != domain.TargetStateDispatched {
		t.Fatalf("expected target 0 to remain DISPATCHED, got %+v", targetsByAgent[agentIDs[0]])
	}
	for _, id := range agentIDs[1:] {
		target := targetsByAgent[id]
		if target.State != domain.TargetStateSkipped || target.SkipReason != domain.SkipReasonDeploymentCancelled {
			t.Fatalf("expected target %s SKIPPED (%s), got %+v", id, domain.SkipReasonDeploymentCancelled, target)
		}
	}

	if _, err := store.CancelDeployment(ctx, depID, now.Add(2*time.Minute)); !errors.Is(err, domain.ErrDeploymentAlreadyTerminal) {
		t.Fatalf("expected ErrDeploymentAlreadyTerminal on second cancel, got %v", err)
	}
}
