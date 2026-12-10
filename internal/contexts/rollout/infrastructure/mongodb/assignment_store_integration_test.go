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

	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	driver "go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func testMongoURI() string {
	for _, key := range []string{"FLEET_TEST_MONGO_URI", "FLEET_MONGODB_URI", "MONGODB_URI"} {
		if v := os.Getenv(key); v != "" {
			return v
		}
	}
	return ""
}

func newRolloutTestDatabase(t *testing.T) (context.Context, *driver.Database) {
	t.Helper()
	uri := testMongoURI()
	if uri == "" {
		if strings.EqualFold(strings.TrimSpace(os.Getenv("FLEET_REQUIRE_INTEGRATION")), "true") {
			t.Fatal("FLEET_REQUIRE_INTEGRATION=true requires FLEET_MONGODB_URI or FLEET_TEST_MONGO_URI")
		}
		t.Skip("set FLEET_TEST_MONGO_URI or FLEET_MONGODB_URI to run rollout MongoDB integration tests")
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

	dbName := "fleet_rollout_test_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	db := client.Database(dbName)
	t.Cleanup(func() {
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer dropCancel()
		_ = db.Drop(dropCtx)
	})
	return ctx, db
}

func TestInitializeSchemaIdempotentAndStrict(t *testing.T) {
	ctx, db := newRolloutTestDatabase(t)

	if err := InitializeSchema(ctx, db); err != nil {
		t.Fatalf("first InitializeSchema() failed: %v", err)
	}
	if err := InitializeSchema(ctx, db); err != nil {
		t.Fatalf("second InitializeSchema() failed: %v", err)
	}

	cursor, err := db.Collection(assignmentsCollectionName).Indexes().List(ctx)
	if err != nil {
		t.Fatalf("list indexes: %v", err)
	}
	var indexes []struct {
		Name string `bson:"name"`
	}
	if err := cursor.All(ctx, &indexes); err != nil {
		t.Fatalf("decode indexes: %v", err)
	}
	gotNames := make([]string, 0, len(indexes))
	for _, idx := range indexes {
		gotNames = append(gotNames, idx.Name)
	}
	sort.Strings(gotNames)
	wantNames := []string{
		"_id_",
		"ix_assignments_agent_enrollment_state",
		"ix_assignments_managed_owner",
		"ix_assignments_state_updated",
	}
	if !reflect.DeepEqual(gotNames, wantNames) {
		t.Fatalf("indexes = %v, want %v", gotNames, wantNames)
	}

	if _, err := db.Collection(assignmentsCollectionName).InsertOne(ctx, bson.M{"_id": "bad"}); err == nil {
		t.Fatalf("expected strict $jsonSchema failure on malformed insert")
	}
}

func TestMongoAssignmentStoreUpsertAndGet(t *testing.T) {
	ctx, db := newRolloutTestDatabase(t)
	if err := InitializeSchema(ctx, db); err != nil {
		t.Fatalf("InitializeSchema() failed: %v", err)
	}
	store, err := NewMongoAssignmentStore(db)
	if err != nil {
		t.Fatalf("NewMongoAssignmentStore() failed: %v", err)
	}

	agentID := "11111111-1111-4111-8111-111111111111"
	rev1 := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	hash1 := strings.Repeat("a", 64)
	effHash := strings.Repeat("e", 64)
	now := time.Date(2026, 12, 8, 15, 0, 0, 0, time.UTC)

	if _, err := store.GetByAgentID(ctx, agentID); !errors.Is(err, domain.ErrAssignmentNotFound) {
		t.Fatalf("expected ErrAssignmentNotFound, got %v", err)
	}

	a := domain.Assignment{
		AgentID:           agentID,
		EnrollmentID:      "enroll-1",
		ManagedBy:         domain.ManagedByManual,
		OwnerID:           "admin-1",
		DesiredRevisionID: rev1,
		DesiredHash:       hash1,
		State:             domain.AssignmentStateDesired,
		UpdatedBy:         "admin-1",
		UpdatedAt:         now,
	}
	if err := store.Upsert(ctx, a); err != nil {
		t.Fatalf("Upsert DESIRED failed: %v", err)
	}

	persisted, err := store.GetByAgentID(ctx, agentID)
	if err != nil {
		t.Fatalf("GetByAgentID after DESIRED failed: %v", err)
	}
	if persisted.Version != 1 {
		t.Fatalf("expected Version=1 after initial upsert, got %d", persisted.Version)
	}

	persisted.State = domain.AssignmentStateEffective
	persisted.ReportedHash = hash1
	persisted.EffectiveHash = effHash
	persisted.EffectiveAt = now.Add(time.Second)
	persisted.UpdatedAt = now.Add(time.Second)
	if err := store.Upsert(ctx, persisted); err != nil {
		t.Fatalf("Upsert EFFECTIVE failed: %v", err)
	}

	got, err := store.GetByAgentID(ctx, agentID)
	if err != nil {
		t.Fatalf("GetByAgentID failed: %v", err)
	}
	if got.State != domain.AssignmentStateEffective || got.EffectiveHash != effHash || got.EffectiveAt.IsZero() || got.Version != 2 {
		t.Fatalf("unexpected persisted assignment: %+v", got)
	}
}

func TestMongoAssignmentStoreInitialConflictAndCollModUpgrade(t *testing.T) {
	ctx, db := newRolloutTestDatabase(t)

	// Simulate an existing Batch 7 collection validator before running InitializeSchema.
	opts := options.CreateCollection().
		SetValidator(legacyBatch7AssignmentCollectionValidator()).
		SetValidationLevel("strict").
		SetValidationAction("error")
	if err := db.CreateCollection(ctx, assignmentsCollectionName, opts); err != nil {
		t.Fatalf("CreateCollection legacy Batch 7 failed: %v", err)
	}

	if err := InitializeSchema(ctx, db); err != nil {
		t.Fatalf("InitializeSchema collMod upgrade failed: %v", err)
	}
	store, err := NewMongoAssignmentStore(db)
	if err != nil {
		t.Fatalf("NewMongoAssignmentStore failed: %v", err)
	}

	agentID := "22222222-2222-4222-8222-222222222222"
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

	conflict := domain.Assignment{
		AgentID:      agentID,
		EnrollmentID: "enroll-conflict-1",
		ManagedBy:    domain.ManagedByPolicy,
		OwnerID:      "pol-a,pol-b",
		State:        domain.AssignmentStateConflict,
		LastError:    "conflicting policies require distinct revisions",
		UpdatedBy:    "policy-engine",
		UpdatedAt:    now,
	}
	if err := store.Upsert(ctx, conflict); err != nil {
		t.Fatalf("Upsert initial CONFLICT without desired_revision_id/desired_hash failed: %v", err)
	}

	got, err := store.GetByAgentID(ctx, agentID)
	if err != nil {
		t.Fatalf("GetByAgentID CONFLICT failed: %v", err)
	}
	if got.State != domain.AssignmentStateConflict || got.DesiredRevisionID != "" || got.DesiredHash != "" || got.Version != 1 {
		t.Fatalf("unexpected persisted CONFLICT assignment: %+v", got)
	}

	// Non-CONFLICT states must still require desired_revision_id and desired_hash.
	invalidDesired := domain.Assignment{
		AgentID:      "33333333-3333-4333-8333-333333333333",
		EnrollmentID: "enroll-invalid-1",
		ManagedBy:    domain.ManagedByPolicy,
		State:        domain.AssignmentStateDesired,
		UpdatedBy:    "policy-engine",
		UpdatedAt:    now,
	}
	if err := store.Upsert(ctx, invalidDesired); err == nil {
		t.Fatalf("expected strict $jsonSchema rejection for DESIRED assignment missing desired_revision_id/desired_hash")
	}
}

func TestMongoAssignmentStoreOptimisticCASRejectsStaleVersion(t *testing.T) {
	ctx, db := newRolloutTestDatabase(t)
	if err := InitializeSchema(ctx, db); err != nil {
		t.Fatalf("InitializeSchema failed: %v", err)
	}
	store, err := NewMongoAssignmentStore(db)
	if err != nil {
		t.Fatalf("NewMongoAssignmentStore failed: %v", err)
	}

	agentID := "44444444-4444-4444-8444-444444444444"
	rev1 := "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	hash1 := strings.Repeat("b", 64)
	now := time.Date(2026, 12, 9, 10, 5, 0, 0, time.UTC)

	initial := domain.Assignment{
		AgentID:           agentID,
		EnrollmentID:      "enroll-cas-1",
		ManagedBy:         domain.ManagedByPolicy,
		OwnerID:           "policy-1",
		DesiredRevisionID: rev1,
		DesiredHash:       hash1,
		State:             domain.AssignmentStateEffective,
		UpdatedBy:         "policy-engine",
		UpdatedAt:         now,
	}
	if err := store.Upsert(ctx, initial); err != nil {
		t.Fatalf("initial Upsert failed: %v", err)
	}

	staleCopy, err := store.GetByAgentID(ctx, agentID)
	if err != nil {
		t.Fatalf("GetByAgentID failed: %v", err)
	}

	// Concurrent MANUAL override succeeds and advances version to 2.
	manualOverride := staleCopy
	manualOverride.ManagedBy = domain.ManagedByManual
	manualOverride.OwnerID = "operator-1"
	manualOverride.UpdatedBy = "operator-1"
	manualOverride.UpdatedAt = now.Add(time.Second)
	if err := store.Upsert(ctx, manualOverride); err != nil {
		t.Fatalf("manual override Upsert failed: %v", err)
	}

	// Stale POLICY writer attempting to write with Version=1 must fail with ErrAssignmentVersionConflict.
	staleCopy.DriftFailures = 1
	staleCopy.State = domain.AssignmentStateFailed
	if err := store.Upsert(ctx, staleCopy); !errors.Is(err, domain.ErrAssignmentVersionConflict) {
		t.Fatalf("expected ErrAssignmentVersionConflict for stale CAS write, got %v", err)
	}

	// Verify MANUAL ownership remains intact.
	after, err := store.GetByAgentID(ctx, agentID)
	if err != nil {
		t.Fatalf("GetByAgentID after stale write failed: %v", err)
	}
	if after.ManagedBy != domain.ManagedByManual || after.Version != 2 {
		t.Fatalf("expected MANUAL ownership at Version=2 preserved, got %+v", after)
	}
}
