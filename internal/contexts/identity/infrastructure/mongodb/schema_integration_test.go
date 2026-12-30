//go:build integration

package mongodb

import (
	"context"
	"os"
	"reflect"
	"sort"
	"strconv"
	"sync"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	driver "go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func TestInitializeSchemaCreatesValidatorsAndIndexesIdempotently(t *testing.T) {
	ctx, database := newMigrationTestDatabase(t)

	if err := InitializeSchema(ctx, database); err != nil {
		t.Fatalf("InitializeSchema() failed: %v", err)
	}
	assertIndexNames(t, ctx, database.Collection(agentsCollectionName), []string{"_id_", "last_seen_at_-1", "lifecycle_status_1_last_seen_at_1"})
	assertIndexNames(t, ctx, database.Collection(enrollmentsCollectionName), []string{
		"_id_", "invitation_id_1", "agent_id_active_1", "node_id_active_1", "agent_id_enrolled_at_1", "agent_id_status_enrolled_at_1", "node_id_status_enrolled_at_1", "enrolled_at_1", "event_published_at_1_enrolled_at_1",
	})
	assertIndexNames(t, ctx, database.Collection(credentialsCollectionName), []string{
		"_id_", "credential_hash_1", "enrollment_id_1_scope_active_1", "instance_uid_active_opamp_1", "enrollment_id_1",
	})
	assertIndexNames(t, ctx, database.Collection(invitationsCollectionName), []string{
		"_id_", "core_principal_id_1_idempotency_hash_1", "invitation_id_1", "node_id_1_status_1", "status_1_expires_at_1", "token_hash_1",
	})
	assertIndexNames(t, ctx, database.Collection(invitationEscrowName), []string{"_id_", "expires_at_1"})
	assertIndexNames(t, ctx, database.Collection(attemptsCollectionName), []string{
		"_id_", "agent_id_history_1", "attempt_id_1", "expires_at_1",
	})
	assertIdentityIndexOptions(t, ctx, database)

	// Re-running on an already initialized database is idempotent and recreates missing indexes.
	if err := database.Collection(enrollmentsCollectionName).Indexes().DropOne(ctx, "agent_id_active_1"); err != nil {
		t.Fatalf("drop index for restart test: %v", err)
	}
	if err := InitializeSchema(ctx, database); err != nil {
		t.Fatalf("restart InitializeSchema() failed: %v", err)
	}
	assertIndexNames(t, ctx, database.Collection(enrollmentsCollectionName), []string{
		"_id_", "invitation_id_1", "agent_id_active_1", "node_id_active_1", "agent_id_enrolled_at_1", "agent_id_status_enrolled_at_1", "node_id_status_enrolled_at_1", "enrolled_at_1", "event_published_at_1_enrolled_at_1",
	})
}

func TestConcurrentInitializeSchemaConverges(t *testing.T) {
	ctx, database := newMigrationTestDatabase(t)
	const attempts = 4
	var wait sync.WaitGroup
	errs := make(chan error, attempts)
	for range attempts {
		wait.Add(1)
		go func() {
			defer wait.Done()
			errs <- InitializeSchema(ctx, database)
		}()
	}
	wait.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent InitializeSchema() failed: %v", err)
		}
	}
}

func TestInitializeSchemaFailsClosedOnLegacyCollectionsWithoutMutation(t *testing.T) {
	for _, legacyName := range []string{legacyInstallationsCollectionName, legacyMigrationsCollectionName} {
		t.Run(legacyName, func(t *testing.T) {
			ctx, database := newMigrationTestDatabase(t)
			if _, err := database.Collection(legacyName).InsertOne(ctx, bson.M{"_id": "keep-me", "marker": "preserved"}); err != nil {
				t.Fatalf("seed legacy collection %q: %v", legacyName, err)
			}
			if err := InitializeSchema(ctx, database); err == nil {
				t.Fatalf("InitializeSchema must fail closed when legacy collection %q exists", legacyName)
			}
			count, err := database.Collection(legacyName).CountDocuments(ctx, bson.M{"_id": "keep-me"})
			if err != nil || count != 1 {
				t.Fatalf("legacy collection %q was mutated or dropped: count=%d err=%v", legacyName, count, err)
			}
			names, err := database.ListCollectionNames(ctx, bson.M{"name": agentsCollectionName})
			if err != nil || len(names) != 0 {
				t.Fatalf("failed legacy startup must not create new collections: names=%v err=%v", names, err)
			}
		})
	}
}

func TestInitializeSchemaFailsClosedOnConflictingIndexOrValidator(t *testing.T) {
	ctx, database := newMigrationTestDatabase(t)
	if err := InitializeSchema(ctx, database); err != nil {
		t.Fatal(err)
	}
	if err := database.Collection(credentialsCollectionName).Indexes().DropOne(ctx, "credential_hash_1"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Collection(credentialsCollectionName).Indexes().CreateOne(ctx, driver.IndexModel{
		Keys:    bson.D{{Key: "credential_hash", Value: 1}},
		Options: options.Index().SetName("credential_hash_1"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := InitializeSchema(ctx, database); err == nil {
		t.Fatal("InitializeSchema must fail closed on conflicting index definition")
	}

	ctx2, db2 := newMigrationTestDatabase(t)
	if err := db2.CreateCollection(ctx2, agentsCollectionName); err != nil {
		t.Fatal(err)
	}
	if err := InitializeSchema(ctx2, db2); err == nil {
		t.Fatal("InitializeSchema must fail closed when core collection lacks strict schema validator")
	}
}

func TestSchemaValidatorsAndPartialIndexesEnforceInvariants(t *testing.T) {
	ctx, database := newMigrationTestDatabase(t)
	if err := InitializeSchema(ctx, database); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	const validUUID = "bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5"
	const secondUUID = "11111111-2222-4333-8444-555555555555"

	agents := database.Collection(agentsCollectionName)
	if _, err := agents.InsertOne(ctx, bson.M{"_id": "not-a-uuid", "registered_at": now}); err == nil {
		t.Fatal("agent validator accepted non-UUID _id")
	}
	if _, err := agents.InsertOne(ctx, bson.M{"_id": validUUID, "registered_at": now, "extra": true}); err == nil {
		t.Fatal("agent validator accepted unknown property")
	}
	if _, err := agents.InsertOne(ctx, bson.M{"_id": validUUID, "registered_at": now}); err != nil {
		t.Fatalf("valid agent rejected: %v", err)
	}

	enrollments := database.Collection(enrollmentsCollectionName)
	if _, err := enrollments.InsertOne(ctx, bson.M{
		"_id": "e1", "agent_id": "BAD", "invitation_id": "i1", "status": "ACTIVE", "enrolled_at": now,
	}); err == nil {
		t.Fatal("enrollment validator accepted non-UUID agent_id")
	}
	if _, err := enrollments.InsertOne(ctx, bson.M{
		"_id": "e1", "agent_id": validUUID, "invitation_id": "i1", "node_id": "node-1", "status": "ACTIVE", "enrolled_at": now,
	}); err != nil {
		t.Fatalf("valid active enrollment rejected: %v", err)
	}
	// Partial unique index prevents two ACTIVE enrollments for same Agent or Node.
	if _, err := enrollments.InsertOne(ctx, bson.M{
		"_id": "e2", "agent_id": validUUID, "invitation_id": "i2", "node_id": "node-2", "status": "ACTIVE", "enrolled_at": now,
	}); !driver.IsDuplicateKeyError(err) {
		t.Fatalf("duplicate active agent enrollment error=%v", err)
	}
	if _, err := enrollments.InsertOne(ctx, bson.M{
		"_id": "e3", "agent_id": secondUUID, "invitation_id": "i3", "node_id": "node-1", "status": "ACTIVE", "enrolled_at": now,
	}); !driver.IsDuplicateKeyError(err) {
		t.Fatalf("duplicate active node enrollment error=%v", err)
	}
	// Revoked historical enrollments do not conflict.
	if _, err := enrollments.InsertOne(ctx, bson.M{
		"_id": "e4", "agent_id": validUUID, "invitation_id": "i4", "node_id": "node-1", "status": "REVOKED", "enrolled_at": now, "revoked_at": now,
	}); err != nil {
		t.Fatalf("revoked enrollment rejected: %v", err)
	}

	creds := database.Collection(credentialsCollectionName)
	if _, err := creds.InsertOne(ctx, bson.M{
		"_id": "c-otlp-uid", "enrollment_id": "e1", "agent_id": validUUID,
		"credential_hash": "h-uid", "scope": "otlp.write", "status": "ACTIVE",
		"issued_at": now, "instance_uid": "0123456789abcdef0123456789abcdef",
	}); err == nil {
		t.Fatal("credential validator accepted instance_uid on otlp.write credential")
	}
	if _, err := creds.InsertOne(ctx, bson.M{
		"_id": "c-opamp", "enrollment_id": "e1", "agent_id": validUUID,
		"credential_hash": "h-opamp", "scope": "opamp.connect", "status": "ACTIVE",
		"issued_at": now, "instance_uid": "0123456789abcdef0123456789abcdef",
	}); err != nil {
		t.Fatalf("valid opamp credential rejected: %v", err)
	}
	if _, err := creds.InsertOne(ctx, bson.M{
		"_id": "c-opamp-dup", "enrollment_id": "e1", "agent_id": validUUID,
		"credential_hash": "h-opamp-2", "scope": "opamp.connect", "status": "ACTIVE",
		"issued_at": now,
	}); !driver.IsDuplicateKeyError(err) {
		t.Fatalf("duplicate active (enrollment_id, scope) error=%v", err)
	}
}

func newMigrationTestDatabase(t *testing.T) (context.Context, *driver.Database) {
	t.Helper()
	uri := os.Getenv("FLEET_MONGODB_URI")
	if uri == "" {
		uri = os.Getenv("MONGODB_URI")
	}
	if uri == "" {
		requireIntegrationDependency(t, "set FLEET_MONGODB_URI or MONGODB_URI to run Mongo identity integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	client, err := driver.Connect(options.Client().ApplyURI(uri).SetTimeout(5 * time.Second))
	if err != nil {
		t.Fatal("connect MongoDB", err)
	}
	databaseName := "fleet_identity_schema_test_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	database := client.Database(databaseName)
	t.Logf("Mongo integration database: %s (dropped by test cleanup)", databaseName)
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanupCancel()
		if err := database.Drop(cleanupCtx); err != nil {
			t.Errorf("drop schema test database: %v", err)
		}
		if err := client.Disconnect(cleanupCtx); err != nil {
			t.Errorf("disconnect MongoDB test client: %v", err)
		}
	})
	if err := client.Ping(ctx, nil); err != nil {
		t.Fatal("ping MongoDB", err)
	}
	return ctx, database
}

func assertIdentityIndexOptions(t *testing.T, ctx context.Context, database *driver.Database) {
	t.Helper()
	for _, tc := range []struct {
		collection string
		nonUnique  map[string]bool
	}{
		{enrollmentsCollectionName, map[string]bool{
			"agent_id_enrolled_at_1":             true,
			"agent_id_status_enrolled_at_1":      true,
			"node_id_status_enrolled_at_1":       true,
			"enrolled_at_1":                      true,
			"event_published_at_1_enrolled_at_1": true,
		}},
		{credentialsCollectionName, map[string]bool{"enrollment_id_1": true}},
	} {
		cursor, err := database.Collection(tc.collection).Indexes().List(ctx)
		if err != nil {
			t.Fatalf("list %s indexes: %v", tc.collection, err)
		}
		var indexes []bson.D
		if err := cursor.All(ctx, &indexes); err != nil {
			t.Fatalf("decode %s indexes: %v", tc.collection, err)
		}
		for _, index := range indexes {
			name, _ := documentValue(index, "name").(string)
			if name == "_id_" || tc.nonUnique[name] {
				continue
			}
			if unique, _ := documentValue(index, "unique").(bool); !unique {
				t.Errorf("%s index %q is not unique", tc.collection, name)
			}
		}
	}
}

func documentValue(document bson.D, key string) any {
	for _, element := range document {
		if element.Key == key {
			return element.Value
		}
	}
	return nil
}

func assertIndexNames(t *testing.T, ctx context.Context, collection *driver.Collection, want []string) {
	t.Helper()
	cursor, err := collection.Indexes().List(ctx)
	if err != nil {
		t.Fatal("list collection indexes", err)
	}
	var indexes []struct {
		Name string `bson:"name"`
	}
	if err := cursor.All(ctx, &indexes); err != nil {
		t.Fatal("decode collection indexes", err)
	}
	got := make([]string, 0, len(indexes))
	for _, index := range indexes {
		got = append(got, index.Name)
	}
	sort.Strings(got)
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("index names = %v, want %v", got, want)
	}
}
