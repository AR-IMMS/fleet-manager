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
