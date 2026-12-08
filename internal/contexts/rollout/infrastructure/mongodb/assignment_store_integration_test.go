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

	a.State = domain.AssignmentStateEffective
	a.ReportedHash = hash1
	a.EffectiveHash = effHash
	a.EffectiveAt = now.Add(time.Second)
	a.UpdatedAt = now.Add(time.Second)
	if err := store.Upsert(ctx, a); err != nil {
		t.Fatalf("Upsert EFFECTIVE failed: %v", err)
	}

	got, err := store.GetByAgentID(ctx, agentID)
	if err != nil {
		t.Fatalf("GetByAgentID failed: %v", err)
	}
	if got.State != domain.AssignmentStateEffective || got.EffectiveHash != effHash || got.EffectiveAt.IsZero() {
		t.Fatalf("unexpected persisted assignment: %+v", got)
	}
}
