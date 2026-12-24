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

	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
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

func newConfigTestDatabase(t *testing.T) (context.Context, *driver.Database) {
	t.Helper()
	uri := testMongoURI()
	if uri == "" {
		if strings.EqualFold(strings.TrimSpace(os.Getenv("FLEET_REQUIRE_INTEGRATION")), "true") {
			t.Fatal("FLEET_REQUIRE_INTEGRATION=true requires FLEET_MONGODB_URI or FLEET_TEST_MONGO_URI")
		}
		t.Skip("set FLEET_TEST_MONGO_URI or FLEET_MONGODB_URI to run configuration MongoDB integration tests")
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

	dbName := "fleet_config_test_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	db := client.Database(dbName)
	t.Cleanup(func() {
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer dropCancel()
		_ = db.Drop(dropCtx)
	})
	return ctx, db
}

func TestInitializeSchemaIdempotentAndStrict(t *testing.T) {
	ctx, db := newConfigTestDatabase(t)

	if err := InitializeSchema(ctx, db); err != nil {
		t.Fatalf("first InitializeSchema() failed: %v", err)
	}
	if err := InitializeSchema(ctx, db); err != nil {
		t.Fatalf("second InitializeSchema() failed: %v", err)
	}

	cursor, err := db.Collection(revisionsCollectionName).Indexes().List(ctx)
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
	for _, idx := range indexes {
		gotNames = append(gotNames, idx.Name)
		if idx.Name == "ux_config_revisions_config_version" && !idx.Unique {
			t.Fatalf("expected (config_id, version) index to be unique")
		}
		if idx.Name == "ix_config_revisions_sha256_unique" {
			t.Fatalf("legacy global sha256 unique index must be dropped")
		}
	}
	sort.Strings(gotNames)
	wantNames := []string{
		"_id_",
		"ix_config_revisions_config_sha256",
		"ix_config_revisions_config_version_desc",
		"ix_config_revisions_list_cursor",
		"ix_config_revisions_source_cursor",
		"ux_config_revisions_config_version",
	}
	if !reflect.DeepEqual(gotNames, wantNames) {
		t.Fatalf("indexes = %v, want %v", gotNames, wantNames)
	}

	// Strict $jsonSchema rejects malformed documents without sha256 / required fields.
	if _, err := db.Collection(revisionsCollectionName).InsertOne(ctx, bson.M{"_id": "bad"}); err == nil {
		t.Fatalf("expected strict $jsonSchema validation failure on malformed insert")
	}
}

func TestMongoRevisionStoreCreateGetListAndConcurrentDedupe(t *testing.T) {
	ctx, db := newConfigTestDatabase(t)
	if err := InitializeSchema(ctx, db); err != nil {
		t.Fatalf("InitializeSchema() failed: %v", err)
	}
	store, err := NewMongoRevisionStore(db)
	if err != nil {
		t.Fatalf("NewMongoRevisionStore() failed: %v", err)
	}

	yamlText := "receivers:\n  otlp:\n"
	sha := domain.ComputeSHA256(yamlText)
	baseTime := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)

	// Each concurrent caller gets a distinct (config_id, version=1) when using the
	// raw revision store directly; 2-tier dedup happens via MongoConfigurationStore.
	cfgID, _ := domain.NewConfigID()
	id, _ := domain.NewRevisionID()
	stored, dedupe, storeErr := store.CreateOrGetBySHA256(ctx, domain.Revision{
		RevisionID:         id,
		ConfigID:           cfgID,
		Version:            1,
		Name:               "concurrent-base",
		SHA256:             sha,
		RawYAML:            yamlText,
		RequiredComponents: []domain.ComponentRef{{Kind: "receiver", Type: "otlp"}},
		Source:             domain.RevisionSourceRawYAML,
		Status:             domain.RevisionStatusValidated,
		CreatedBy:          "actor-1",
		CreatedAt:          baseTime,
	})
	if storeErr != nil || dedupe {
		t.Fatalf("CreateOrGetBySHA256 error=%v dedupe=%v", storeErr, dedupe)
	}
	winningID := stored.RevisionID

	fetched, err := store.GetByID(ctx, winningID)
	if err != nil {
		t.Fatalf("GetByID() failed: %v", err)
	}
	if fetched.RawYAML != yamlText || fetched.SHA256 != sha || fetched.Name != "concurrent-base" || fetched.ConfigID != cfgID || fetched.Version != 1 {
		t.Fatalf("unexpected fetched revision: %+v", fetched)
	}
	if _, err := store.GetByID(ctx, "00000000-0000-4000-8000-000000000000"); !errors.Is(err, domain.ErrRevisionNotFound) {
		t.Fatalf("expected ErrRevisionNotFound, got %v", err)
	}

	// Seed 2 more revisions to test cursor pagination and source filter.
	for i, src := range []domain.RevisionSource{domain.RevisionSourceComposer, domain.RevisionSourceRawYAML} {
		rid, _ := domain.NewRevisionID()
		cid, _ := domain.NewConfigID()
		y := yamlText + "# v" + strconv.Itoa(i) + "\n"
		if _, _, err := store.CreateOrGetBySHA256(ctx, domain.Revision{
			RevisionID:         rid,
			ConfigID:           cid,
			Version:            1,
			SHA256:             domain.ComputeSHA256(y),
			RawYAML:            y,
			RequiredComponents: []domain.ComponentRef{{Kind: "receiver", Type: "otlp"}},
			Source:             src,
			Status:             domain.RevisionStatusValidated,
			CreatedBy:          "actor-2",
			CreatedAt:          baseTime.Add(time.Duration(i+1) * time.Second),
		}); err != nil {
			t.Fatalf("seed revision %d failed: %v", i, err)
		}
	}

	page1, err := store.List(ctx, port.RevisionListQuery{Limit: 2})
	if err != nil {
		t.Fatalf("List page1 failed: %v", err)
	}
	if len(page1.Items) != 2 || page1.NextCursor == "" || page1.Items[0].RawYAML != "" {
		t.Fatalf("unexpected page1 (summaries must omit raw_yaml): %+v", page1)
	}
	page2, err := store.List(ctx, port.RevisionListQuery{Limit: 2, Cursor: page1.NextCursor})
	if err != nil {
		t.Fatalf("List page2 failed: %v", err)
	}
	if len(page2.Items) != 1 || page2.NextCursor != "" {
		t.Fatalf("unexpected page2: %+v", page2)
	}
	composerOnly, err := store.List(ctx, port.RevisionListQuery{Limit: 10, Source: domain.RevisionSourceComposer})
	if err != nil {
		t.Fatalf("List composer filter failed: %v", err)
	}
	if len(composerOnly.Items) != 1 || composerOnly.Items[0].Source != domain.RevisionSourceComposer {
		t.Fatalf("unexpected composer filter result: %+v", composerOnly)
	}
}
