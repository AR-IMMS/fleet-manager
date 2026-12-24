// Package mongodb implements persistent storage for 2-tier configurations and immutable revisions.
package mongodb

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
	platformmongo "github.com/AR-IMMS/fleet-manager/internal/platform/mongodb"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	configurationsCollectionName = "fleet_configurations"
	revisionsCollectionName      = "fleet_config_revisions"

	uuidPattern   = "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$"
	sha256Pattern = "^[0-9a-f]{64}$"
)

// InitializeSchema creates/reconciles fleet_configurations and fleet_config_revisions
// with strict JSON schema validators, drops the legacy global SHA-256 unique index,
// backfills orphan revisions into 1-to-1 configurations idempotently, and ensures indexes.
func InitializeSchema(ctx context.Context, database *mongo.Database) error {
	if ctx == nil {
		return errors.New("configuration schema context is required")
	}
	if database == nil {
		return errors.New("configuration schema database is required")
	}
	if err := platformmongo.EnsureValidatedCollection(
		ctx,
		database,
		configurationsCollectionName,
		configurationCollectionValidator(),
		platformmongo.AutoMigrateEnabled(),
	); err != nil {
		return err
	}
	if _, err := database.Collection(configurationsCollectionName).Indexes().CreateMany(ctx, configurationIndexes()); err != nil {
		return fmt.Errorf("reconcile configuration indexes: %w", err)
	}

	// Drop legacy global sha256 unique index before backfilling or adding 2-tier indexes.
	if err := dropIndexIfExists(ctx, database.Collection(revisionsCollectionName), "ix_config_revisions_sha256_unique"); err != nil {
		return err
	}

	if err := platformmongo.EnsureValidatedCollection(
		ctx,
		database,
		revisionsCollectionName,
		revisionCollectionValidator(),
		platformmongo.AutoMigrateEnabled(),
	); err != nil {
		return err
	}
	if err := backfillOrphanRevisions(ctx, database); err != nil {
		return err
	}
	if _, err := database.Collection(revisionsCollectionName).Indexes().CreateMany(ctx, revisionIndexes()); err != nil {
		return fmt.Errorf("reconcile configuration revision indexes: %w", err)
	}
	return nil
}

func dropIndexIfExists(ctx context.Context, col *mongo.Collection, name string) error {
	if err := col.Indexes().DropOne(ctx, name); err != nil {
		// Ignore NamespaceNotFound (26) and IndexNotFound (27) for idempotent startup.
		var cmdErr mongo.CommandError
		if errors.As(err, &cmdErr) && (cmdErr.Code == 26 || cmdErr.Code == 27) {
			return nil
		}
		if strings.Contains(err.Error(), "index not found") || strings.Contains(err.Error(), "ns does not exist") {
			return nil
		}
		return fmt.Errorf("drop legacy index %q on %s: %w", name, col.Name(), err)
	}
	return nil
}

func componentArraySchema() bson.M {
	return bson.M{
		"bsonType": "array",
		"items": bson.M{
			"bsonType":             "object",
			"required":             bson.A{"kind", "type"},
			"additionalProperties": false,
			"properties": bson.M{
				"kind": bson.M{"bsonType": "string", "enum": bson.A{"receiver", "processor", "exporter", "connector", "extension"}},
				"type": bson.M{"bsonType": "string", "minLength": int32(1)},
			},
		},
	}
}

func configurationCollectionValidator() bson.M {
	return bson.M{
		"$jsonSchema": bson.M{
			"bsonType": "object",
			"required": bson.A{
				"_id", "name", "name_normalized", "platform",
				"latest_version", "latest_revision_id", "latest_revision_sha256",
				"latest_source", "latest_required_components",
				"created_by", "created_at", "updated_at",
			},
			"additionalProperties": false,
			"properties": bson.M{
				"_id":                        bson.M{"bsonType": "string", "pattern": uuidPattern},
				"name":                       bson.M{"bsonType": "string", "minLength": int32(1), "maxLength": int32(128)},
				"name_normalized":            bson.M{"bsonType": "string", "minLength": int32(1), "maxLength": int32(128)},
				"description":                bson.M{"bsonType": "string", "maxLength": int32(256)},
				"platform":                   bson.M{"bsonType": "string", "enum": bson.A{"linux", "windows"}},
				"latest_version":             bson.M{"bsonType": bson.A{"int", "long"}, "minimum": int32(1)},
				"latest_revision_id":         bson.M{"bsonType": "string", "pattern": uuidPattern},
				"latest_revision_sha256":     bson.M{"bsonType": "string", "pattern": sha256Pattern},
				"latest_source":              bson.M{"bsonType": "string", "enum": bson.A{"RAW_YAML", "COMPOSER"}},
				"latest_required_components": componentArraySchema(),
				"created_by":                 bson.M{"bsonType": "string", "minLength": int32(1)},
				"created_at":                 bson.M{"bsonType": "date"},
				"updated_at":                 bson.M{"bsonType": "date"},
			},
		},
	}
}

func configurationIndexes() []mongo.IndexModel {
	return []mongo.IndexModel{
		{
			Keys:    bson.D{{Key: "name_normalized", Value: 1}},
			Options: options.Index().SetName("ux_configurations_name_normalized").SetUnique(true),
		},
		{
			Keys:    bson.D{{Key: "updated_at", Value: -1}, {Key: "_id", Value: -1}},
			Options: options.Index().SetName("ix_configurations_updated_cursor"),
		},
		{
			Keys:    bson.D{{Key: "platform", Value: 1}, {Key: "updated_at", Value: -1}, {Key: "_id", Value: -1}},
			Options: options.Index().SetName("ix_configurations_platform_updated"),
		},
		{
			Keys:    bson.D{{Key: "latest_source", Value: 1}, {Key: "updated_at", Value: -1}, {Key: "_id", Value: -1}},
			Options: options.Index().SetName("ix_configurations_source_updated"),
		},
	}
}

func revisionCollectionValidator() bson.M {
	return bson.M{
		"$jsonSchema": bson.M{
			"bsonType":             "object",
			"required":             bson.A{"_id", "config_id", "version", "sha256", "raw_yaml", "required_components", "source", "status", "created_by", "created_at"},
			"additionalProperties": false,
			"properties": bson.M{
				"_id":                 bson.M{"bsonType": "string", "pattern": uuidPattern},
				"config_id":           bson.M{"bsonType": "string", "pattern": uuidPattern},
				"version":             bson.M{"bsonType": bson.A{"int", "long"}, "minimum": int32(1)},
				"sha256":              bson.M{"bsonType": "string", "pattern": sha256Pattern},
				"raw_yaml":            bson.M{"bsonType": "string", "minLength": int32(1)},
				"required_components": componentArraySchema(),
				"source":              bson.M{"bsonType": "string", "enum": bson.A{"RAW_YAML", "COMPOSER"}},
				"status":              bson.M{"bsonType": "string", "enum": bson.A{"VALIDATED"}},
				"name":                bson.M{"bsonType": "string", "minLength": int32(1), "maxLength": int32(128)},
				"description":         bson.M{"bsonType": "string"},
				"change_note":         bson.M{"bsonType": "string", "maxLength": int32(256)},
				"created_by":          bson.M{"bsonType": "string", "minLength": int32(1)},
				"created_at":          bson.M{"bsonType": "date"},
			},
		},
	}
}

func revisionIndexes() []mongo.IndexModel {
	return []mongo.IndexModel{
		{
			Keys:    bson.D{{Key: "config_id", Value: 1}, {Key: "version", Value: 1}},
			Options: options.Index().SetName("ux_config_revisions_config_version").SetUnique(true),
		},
		{
			Keys:    bson.D{{Key: "config_id", Value: 1}, {Key: "version", Value: -1}},
			Options: options.Index().SetName("ix_config_revisions_config_version_desc"),
		},
		{
			Keys:    bson.D{{Key: "config_id", Value: 1}, {Key: "sha256", Value: 1}},
			Options: options.Index().SetName("ix_config_revisions_config_sha256"),
		},
		{
			Keys:    bson.D{{Key: "created_at", Value: -1}, {Key: "_id", Value: -1}},
			Options: options.Index().SetName("ix_config_revisions_list_cursor"),
		},
		{
			Keys:    bson.D{{Key: "source", Value: 1}, {Key: "created_at", Value: -1}, {Key: "_id", Value: -1}},
			Options: options.Index().SetName("ix_config_revisions_source_cursor"),
		},
	}
}

func backfillOrphanRevisions(ctx context.Context, database *mongo.Database) error {
	revCol := database.Collection(revisionsCollectionName)
	cfgCol := database.Collection(configurationsCollectionName)

	cursor, err := revCol.Find(ctx, bson.M{"config_id": bson.M{"$exists": false}}, options.Find().SetSort(bson.D{{Key: "created_at", Value: 1}, {Key: "_id", Value: 1}}))
	if err != nil {
		return fmt.Errorf("query orphan configuration revisions: %w", err)
	}
	defer func() { _ = cursor.Close(ctx) }()

	var orphans []revisionDoc
	if err := cursor.All(ctx, &orphans); err != nil {
		return fmt.Errorf("decode orphan configuration revisions: %w", err)
	}
	for _, doc := range orphans {
		desc := strings.TrimSpace(doc.Description)
		if utf8.RuneCountInString(desc) > domain.MaxDescriptionRunes {
			desc = string([]rune(desc)[:domain.MaxDescriptionRunes])
		}

		var existingCfg configurationDoc
		findErr := cfgCol.FindOne(ctx, bson.M{"latest_revision_id": doc.ID}).Decode(&existingCfg)
		if findErr != nil && !errors.Is(findErr, mongo.ErrNoDocuments) {
			return fmt.Errorf("check existing configuration for orphan revision %q: %w", doc.ID, findErr)
		}

		var cfgID string
		if findErr == nil {
			cfgID = existingCfg.ID
		} else {
			cfgID, err = domain.NewConfigID()
			if err != nil {
				return fmt.Errorf("generate backfill config_id: %w", err)
			}
			baseName := strings.TrimSpace(doc.Name)
			if baseName == "" {
				prefix := doc.SHA256
				if len(prefix) > 7 {
					prefix = prefix[:7]
				}
				baseName = "rev-" + prefix
			}
			name, nameNorm, err := allocateUniqueBackfillName(ctx, cfgCol, baseName, doc.SHA256)
			if err != nil {
				return err
			}
			refs := make([]domain.ComponentRef, 0, len(doc.RequiredComponents))
			for _, c := range doc.RequiredComponents {
				refs = append(refs, domain.ComponentRef{Kind: c.Kind, Type: c.Type})
			}
			ts := doc.CreatedAt.UTC().Truncate(time.Millisecond)
			if ts.IsZero() {
				ts = time.Now().UTC().Truncate(time.Millisecond)
			}
			cfgDoc := configurationDoc{
				ID:                       cfgID,
				Name:                     name,
				NameNormalized:           nameNorm,
				Description:              desc,
				Platform:                 domain.InferPlatformFromComponents(refs, name),
				LatestVersion:            1,
				LatestRevisionID:         doc.ID,
				LatestRevisionSHA256:     doc.SHA256,
				LatestSource:             doc.Source,
				LatestRequiredComponents: doc.RequiredComponents,
				CreatedBy:                doc.CreatedBy,
				CreatedAt:                ts,
				UpdatedAt:                ts,
			}
			if _, err := cfgCol.InsertOne(ctx, cfgDoc); err != nil {
				return fmt.Errorf("insert backfilled configuration for revision %q: %w", doc.ID, err)
			}
		}

		setFields := bson.M{
			"config_id": cfgID,
			"version":   int32(1),
		}
		if desc != "" && doc.ChangeNote == "" {
			setFields["change_note"] = desc
		}
		if _, err := revCol.UpdateOne(ctx, bson.M{"_id": doc.ID}, bson.M{"$set": setFields}); err != nil {
			return fmt.Errorf("backfill revision %q with config_id: %w", doc.ID, err)
		}
	}
	return nil
}

func allocateUniqueBackfillName(ctx context.Context, cfgCol *mongo.Collection, baseName, sha string) (string, string, error) {
	name, norm, err := domain.NormalizeConfigurationName(baseName)
	if err != nil {
		short := sha
		if len(short) > 7 {
			short = short[:7]
		}
		name, norm, err = domain.NormalizeConfigurationName("rev-" + short)
		if err != nil {
			return "", "", err
		}
	}
	count, err := cfgCol.CountDocuments(ctx, bson.M{"name_normalized": norm})
	if err != nil {
		return "", "", fmt.Errorf("check backfill configuration name: %w", err)
	}
	if count == 0 {
		return name, norm, nil
	}
	short := sha
	if len(short) > 7 {
		short = short[:7]
	}
	suffix := "-" + short
	base := name
	if utf8.RuneCountInString(base)+len(suffix) > domain.MaxNameRunes {
		base = string([]rune(base)[:domain.MaxNameRunes-len(suffix)])
	}
	return domain.NormalizeConfigurationName(base + suffix)
}
