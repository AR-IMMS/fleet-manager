package mongodb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
	platformmongo "github.com/AR-IMMS/fleet-manager/internal/platform/mongodb"
)

func TestMongoDeploymentStoreSchemaConcurrentUpdateAndPendingOffline(t *testing.T) {
	uri := strings.TrimSpace(os.Getenv("FLEET_TEST_MONGO_URI"))
	if uri == "" {
		t.Skip("FLEET_TEST_MONGO_URI not set")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	dbName := fmt.Sprintf("fleet_rollout_test_%d", time.Now().UnixNano())
	db, err := platformmongo.Open(ctx, platformmongo.Options{
		URI:              uri,
		Database:         dbName,
		AppName:          "fleet-rollout-test",
		ConnectTimeout:   5 * time.Second,
		OperationTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("open mongodb failed: %v", err)
	}
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanCancel()
		_ = db.Handle().Drop(cleanCtx)
		_ = db.Close(cleanCtx)
	})

	if err := InitializeSchema(ctx, db.Handle()); err != nil {
		t.Fatalf("InitializeSchema failed: %v", err)
	}
	store, err := NewMongoDeploymentStore(db.Handle())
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
			st := domain.TargetStateEffective
			if idx == 7 {
				st = domain.TargetStatePendingOffline
			}
			_, updated, uErr := store.UpdateTarget(ctx, depID, id, port.DeploymentTargetUpdate{
				State:     st,
				ManagedBy: domain.ManagedByDeployment,
				UpdatedAt: now.Add(time.Duration(idx+1) * time.Millisecond),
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
	if got.Summary.Effective != 7 || got.Summary.PendingOffline != 1 || got.Status != domain.DeploymentStatusInProgress {
		t.Fatalf("expected concurrent CAS summary 7 effective + 1 pending_offline, got %+v status=%s", got.Summary, got.Status)
	}

	pending, err := store.FindPendingOfflineByAgentID(ctx, agentIDs[7])
	if err != nil || len(pending) != 1 || pending[0].DeploymentID != depID {
		t.Fatalf("expected 1 pending offline deployment, got %+v err=%v", pending, err)
	}
}
