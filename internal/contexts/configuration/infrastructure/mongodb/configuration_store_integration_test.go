//go:build integration

package mongodb

import (
	"errors"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	driver "go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func TestMongoConfigurationStoreTransactionsDedupRevertAndMigration(t *testing.T) {
	ctx, db := newConfigTestDatabase(t)

	// Simulate legacy 1-tier collection with global unique sha256 index and an orphan revision.
	legacyValidator := bson.M{
		"$jsonSchema": bson.M{
			"bsonType":             "object",
			"required":             bson.A{"_id", "sha256", "raw_yaml", "required_components", "source", "status", "created_by", "created_at"},
			"additionalProperties": false,
			"properties": bson.M{
				"_id":                 bson.M{"bsonType": "string", "pattern": uuidPattern},
				"sha256":              bson.M{"bsonType": "string", "pattern": sha256Pattern},
				"raw_yaml":            bson.M{"bsonType": "string", "minLength": int32(1)},
				"required_components": componentArraySchema(),
				"source":              bson.M{"bsonType": "string", "enum": bson.A{"RAW_YAML", "COMPOSER"}},
				"status":              bson.M{"bsonType": "string", "enum": bson.A{"VALIDATED"}},
				"name":                bson.M{"bsonType": "string", "minLength": int32(1), "maxLength": int32(128)},
				"description":         bson.M{"bsonType": "string"},
				"created_by":          bson.M{"bsonType": "string", "minLength": int32(1)},
				"created_at":          bson.M{"bsonType": "date"},
			},
		},
	}
	if err := db.CreateCollection(ctx, revisionsCollectionName, options.CreateCollection().SetValidator(legacyValidator).SetValidationLevel("strict").SetValidationAction("error")); err != nil {
		t.Fatalf("create legacy revisions collection: %v", err)
	}
	if _, err := db.Collection(revisionsCollectionName).Indexes().CreateOne(ctx, driver.IndexModel{
		Keys:    bson.D{{Key: "sha256", Value: 1}},
		Options: options.Index().SetName("ix_config_revisions_sha256_unique").SetUnique(true),
	}); err != nil {
		t.Fatalf("create legacy sha256 index: %v", err)
	}
	orphanID, _ := domain.NewRevisionID()
	orphanYAML := "receivers:\n  windows_event_log:\n    channel: Application\n"
	orphanSHA := domain.ComputeSHA256(orphanYAML)
	if _, err := db.Collection(revisionsCollectionName).InsertOne(ctx, bson.M{
		"_id":                 orphanID,
		"name":                "win-app-events",
		"sha256":              orphanSHA,
		"raw_yaml":            orphanYAML,
		"required_components": bson.A{bson.M{"kind": "receiver", "type": "windows_event_log"}},
		"source":              "RAW_YAML",
		"status":              "VALIDATED",
		"description":         "Legacy Windows event log",
		"created_by":          "admin",
		"created_at":          time.Now().UTC().Truncate(time.Millisecond),
	}); err != nil {
		t.Fatalf("insert orphan revision: %v", err)
	}

	// Run 2-tier InitializeSchema twice (idempotent).
	if err := InitializeSchema(ctx, db); err != nil {
		t.Fatalf("first InitializeSchema: %v", err)
	}
	if err := InitializeSchema(ctx, db); err != nil {
		t.Fatalf("second InitializeSchema: %v", err)
	}

	// Verify orphan was backfilled into fleet_configurations with inferred platform "windows".
	cfgCount, err := db.Collection(configurationsCollectionName).CountDocuments(ctx, bson.M{"latest_revision_id": orphanID, "platform": "windows"})
	if err != nil || cfgCount != 1 {
		t.Fatalf("expected 1 backfilled windows config, got count=%d err=%v", cfgCount, err)
	}

	store, err := NewMongoConfigurationStore(db)
	if err != nil {
		t.Fatalf("NewMongoConfigurationStore: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	cfgID, _ := domain.NewConfigID()
	rev1ID, _ := domain.NewRevisionID()
	yaml1 := "receivers:\n  host_metrics: {}\n"
	sha1 := domain.ComputeSHA256(yaml1)

	cfg, rev1, err := store.CreateWithInitialRevision(ctx, domain.Configuration{
		ConfigID: cfgID, Name: "Linux-Base", NameNormalized: "linux-base",
		Platform: "linux", LatestVersion: 1, LatestRevisionID: rev1ID,
		LatestRevisionSHA256: sha1, LatestSource: domain.RevisionSourceRawYAML,
		LatestRequiredComponents: []domain.ComponentRef{{Kind: "receiver", Type: "host_metrics"}},
		CreatedBy:                "admin", CreatedAt: now, UpdatedAt: now,
	}, domain.Revision{
		RevisionID: rev1ID, SHA256: sha1, RawYAML: yaml1,
		RequiredComponents: []domain.ComponentRef{{Kind: "receiver", Type: "host_metrics"}},
		Source:             domain.RevisionSourceRawYAML, Status: domain.RevisionStatusValidated,
		ChangeNote: "v1", CreatedBy: "admin", CreatedAt: now,
	})
	if err != nil || cfg.LatestVersion != 1 || rev1.Version != 1 {
		t.Fatalf("CreateWithInitialRevision failed: cfg=%+v rev=%+v err=%v", cfg, rev1, err)
	}

	// Case-insensitive duplicate name rejected.
	dupCfgID, _ := domain.NewConfigID()
	dupRevID, _ := domain.NewRevisionID()
	if _, _, err := store.CreateWithInitialRevision(ctx, domain.Configuration{
		ConfigID: dupCfgID, Name: "linux-base", NameNormalized: "linux-base",
		Platform: "linux", LatestVersion: 1, LatestRevisionID: dupRevID,
		LatestRevisionSHA256: sha1, LatestSource: domain.RevisionSourceRawYAML,
		LatestRequiredComponents: []domain.ComponentRef{{Kind: "receiver", Type: "host_metrics"}},
		CreatedBy:                "admin", CreatedAt: now, UpdatedAt: now,
	}, domain.Revision{
		RevisionID: dupRevID, SHA256: sha1, RawYAML: yaml1,
		RequiredComponents: []domain.ComponentRef{{Kind: "receiver", Type: "host_metrics"}},
		Source:             domain.RevisionSourceRawYAML, Status: domain.RevisionStatusValidated,
		CreatedBy: "admin", CreatedAt: now,
	}); !errors.Is(err, domain.ErrConfigurationNameConflict) {
		t.Fatalf("expected ErrConfigurationNameConflict, got %v", err)
	}

	// Append v2.
	rev2ID, _ := domain.NewRevisionID()
	yaml2 := "receivers:\n  journald: {}\n"
	sha2 := domain.ComputeSHA256(yaml2)
	rev2, dedup2, err := store.AppendRevisionIfChanged(ctx, cfgID, domain.Revision{
		RevisionID: rev2ID, SHA256: sha2, RawYAML: yaml2,
		RequiredComponents: []domain.ComponentRef{{Kind: "receiver", Type: "journald"}},
		Source:             domain.RevisionSourceRawYAML, Status: domain.RevisionStatusValidated,
		ChangeNote: "v2", CreatedBy: "admin", CreatedAt: now.Add(time.Second),
	})
	if err != nil || dedup2 || rev2.Version != 2 {
		t.Fatalf("expected v2 created, got rev=%+v dedup=%v err=%v", rev2, dedup2, err)
	}

	// Repeat v2 -> deduplicated true.
	rev2DupID, _ := domain.NewRevisionID()
	rev2Dup, dedup2b, err := store.AppendRevisionIfChanged(ctx, cfgID, domain.Revision{
		RevisionID: rev2DupID, SHA256: sha2, RawYAML: yaml2,
		RequiredComponents: []domain.ComponentRef{{Kind: "receiver", Type: "journald"}},
		Source:             domain.RevisionSourceRawYAML, Status: domain.RevisionStatusValidated,
		CreatedBy: "admin", CreatedAt: now.Add(2 * time.Second),
	})
	if err != nil || !dedup2b || rev2Dup.RevisionID != rev2ID {
		t.Fatalf("expected v2 dedup, got rev=%+v dedup=%v err=%v", rev2Dup, dedup2b, err)
	}

	// Revert v2 back to v1 YAML -> creates v3!
	rev3ID, _ := domain.NewRevisionID()
	rev3, dedup3, err := store.AppendRevisionIfChanged(ctx, cfgID, domain.Revision{
		RevisionID: rev3ID, SHA256: sha1, RawYAML: yaml1,
		RequiredComponents: []domain.ComponentRef{{Kind: "receiver", Type: "host_metrics"}},
		Source:             domain.RevisionSourceRawYAML, Status: domain.RevisionStatusValidated,
		ChangeNote: "revert to v1", CreatedBy: "admin", CreatedAt: now.Add(3 * time.Second),
	})
	if err != nil || dedup3 || rev3.Version != 3 {
		t.Fatalf("expected v3 on revert, got rev=%+v dedup=%v err=%v", rev3, dedup3, err)
	}

	// ListRevisionsByConfig returns v3, v2, v1.
	page, err := store.ListRevisionsByConfig(ctx, port.ConfigurationRevisionListQuery{ConfigID: cfgID, Limit: 2})
	if err != nil || len(page.Items) != 2 || page.Items[0].Version != 3 || page.Items[1].Version != 2 || page.NextCursor == "" {
		t.Fatalf("unexpected page1: %+v err=%v", page, err)
	}
	page2, err := store.ListRevisionsByConfig(ctx, port.ConfigurationRevisionListQuery{ConfigID: cfgID, Limit: 2, Cursor: page.NextCursor})
	if err != nil || len(page2.Items) != 1 || page2.Items[0].Version != 1 {
		t.Fatalf("unexpected page2: %+v err=%v", page2, err)
	}
}
