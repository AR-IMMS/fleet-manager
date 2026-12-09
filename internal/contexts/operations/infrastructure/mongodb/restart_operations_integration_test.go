//go:build integration

package mongodb

import (
	"context"
	"errors"
	"os"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/domain"
	driver "go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func testOperationsMongoURI() string {
	for _, key := range []string{"FLEET_TEST_MONGO_URI", "FLEET_MONGODB_URI", "MONGODB_URI"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
	}
	return ""
}

func newOperationsTestDatabase(t *testing.T) (context.Context, *driver.Database) {
	t.Helper()
	uri := testOperationsMongoURI()
	if uri == "" {
		if strings.EqualFold(strings.TrimSpace(os.Getenv("FLEET_REQUIRE_INTEGRATION")), "true") {
			t.Fatal("FLEET_REQUIRE_INTEGRATION=true requires FLEET_MONGODB_URI or FLEET_TEST_MONGO_URI")
		}
		t.Skip("set FLEET_TEST_MONGO_URI or FLEET_MONGODB_URI to run operations MongoDB integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)

	client, err := driver.Connect(options.Client().ApplyURI(uri).SetTimeout(5 * time.Second))
	if err != nil {
		t.Fatalf("connect MongoDB: %v", err)
	}
	t.Cleanup(func() {
		discCtx, discCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer discCancel()
		_ = client.Disconnect(discCtx)
	})

	dbName := "fleet_ops_test_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	db := client.Database(dbName)
	t.Cleanup(func() {
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer dropCancel()
		_ = db.Drop(dropCtx)
	})
	return ctx, db
}

func TestRestartOperationsSchemaIndexesAndCRUD(t *testing.T) {
	ctx, db := newOperationsTestDatabase(t)

	if err := InitializeSchema(ctx, db); err != nil {
		t.Fatalf("first InitializeSchema() failed: %v", err)
	}
	if err := InitializeSchema(ctx, db); err != nil {
		t.Fatalf("second InitializeSchema() failed: %v", err)
	}

	cursor, err := db.Collection(restartOperationsCollection).Indexes().List(ctx)
	if err != nil {
		t.Fatalf("list indexes: %v", err)
	}
	var indexes []struct {
		Name   string `bson:"name"`
		Unique bool   `bson:"unique"`
	}
	if err := cursor.All(ctx, &indexes); err != nil {
		t.Fatalf("decode indexes: %v", err)
	}
	gotNames := make([]string, 0, len(indexes))
	uxUnique := false
	for _, idx := range indexes {
		gotNames = append(gotNames, idx.Name)
		if idx.Name == "ux_restart_ops_idempotency" && idx.Unique {
			uxUnique = true
		}
	}
	sort.Strings(gotNames)
	wantNames := []string{
		"_id_",
		"ix_restart_ops_agent_requested",
		"ix_restart_ops_agent_status",
		"ux_restart_ops_idempotency",
	}
	if !reflect.DeepEqual(gotNames, wantNames) {
		t.Fatalf("indexes = %v, want %v", gotNames, wantNames)
	}
	if !uxUnique {
		t.Fatal("expected ux_restart_ops_idempotency to be unique")
	}

	store, err := NewMongoRestartOperationStore(db)
	if err != nil {
		t.Fatalf("NewMongoRestartOperationStore failed: %v", err)
	}

	agentID := "11111111-1111-4111-8111-111111111111"
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

	if _, err := store.GetByID(ctx, "missing-op"); !errors.Is(err, domain.ErrOperationNotFound) {
		t.Fatalf("expected ErrOperationNotFound, got %v", err)
	}

	op1 := domain.RestartOperation{
		OperationID:               "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa1",
		AgentID:                   agentID,
		IdempotencyKey:            "idem-restart-1",
		ActorID:                   "ops-admin",
		Status:                    domain.RestartStatusPending,
		PreviousStartTimeUnixNano: 1700000000000,
		RequestedAt:               now,
		VerifyDeadline:            now.Add(60 * time.Second),
	}
	if err := store.CreatePending(ctx, op1); err != nil {
		t.Fatalf("CreatePending op1 failed: %v", err)
	}

	// Duplicate idempotency_key must fail with ErrIdempotencyConflict via ux_restart_ops_idempotency.
	dup := op1
	dup.OperationID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa2"
	if err := store.CreatePending(ctx, dup); !errors.Is(err, domain.ErrIdempotencyConflict) {
		t.Fatalf("expected ErrIdempotencyConflict on duplicate idempotency_key, got %v", err)
	}

	gotByID, err := store.GetByID(ctx, op1.OperationID)
	if err != nil || gotByID.IdempotencyKey != op1.IdempotencyKey || gotByID.Status != domain.RestartStatusPending {
		t.Fatalf("GetByID mismatch: got=%+v err=%v", gotByID, err)
	}

	gotByIdem, found, err := store.GetByIdempotencyKey(ctx, op1.IdempotencyKey)
	if err != nil || !found || gotByIdem.OperationID != op1.OperationID {
		t.Fatalf("GetByIdempotencyKey mismatch: got=%+v found=%v err=%v", gotByIdem, found, err)
	}

	pending, err := store.FindPendingByAgent(ctx, agentID)
	if err != nil || len(pending) != 1 || pending[0].OperationID != op1.OperationID {
		t.Fatalf("FindPendingByAgent mismatch: got=%+v err=%v", pending, err)
	}

	// UpdateVerification persists verified state and redacts secrets in LastError.
	op1.Status = domain.RestartStatusVerifiedHealthy
	op1.NewStartTimeUnixNano = 1700000050000
	op1.VerifiedAt = now.Add(15 * time.Second)
	op1.LastError = "Authorization: Bearer super_secret_token_999"
	if err := store.UpdateVerification(ctx, op1); err != nil {
		t.Fatalf("UpdateVerification failed: %v", err)
	}

	after, err := store.GetByID(ctx, op1.OperationID)
	if err != nil {
		t.Fatalf("GetByID after update failed: %v", err)
	}
	if after.Status != domain.RestartStatusVerifiedHealthy || after.NewStartTimeUnixNano != 1700000050000 || after.VerifiedAt.IsZero() {
		t.Fatalf("unexpected verified operation: %+v", after)
	}
	if strings.Contains(after.LastError, "super_secret_token_999") {
		t.Fatalf("expected LastError to be redacted, got %q", after.LastError)
	}

	// No longer PENDING after verification.
	pendingAfter, err := store.FindPendingByAgent(ctx, agentID)
	if err != nil || len(pendingAfter) != 0 {
		t.Fatalf("expected 0 pending ops after verification, got %+v err=%v", pendingAfter, err)
	}

	// LatestForAgent returns the newest requested_at operation.
	op2 := domain.RestartOperation{
		OperationID:               "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa3",
		AgentID:                   agentID,
		IdempotencyKey:            "idem-restart-2",
		ActorID:                   "ops-admin",
		Status:                    domain.RestartStatusPending,
		PreviousStartTimeUnixNano: 1700000050000,
		RequestedAt:               now.Add(5 * time.Minute),
		VerifyDeadline:            now.Add(6 * time.Minute),
	}
	if err := store.CreatePending(ctx, op2); err != nil {
		t.Fatalf("CreatePending op2 failed: %v", err)
	}
	latest, found, err := store.LatestForAgent(ctx, agentID)
	if err != nil || !found || latest.OperationID != op2.OperationID {
		t.Fatalf("LatestForAgent mismatch: got=%+v found=%v err=%v", latest, found, err)
	}
}
