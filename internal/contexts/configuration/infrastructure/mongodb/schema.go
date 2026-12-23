// Package mongodb implements persistent storage for immutable configuration revisions.
package mongodb

import (
	"context"
	"errors"
	"fmt"

	platformmongo "github.com/AR-IMMS/fleet-manager/internal/platform/mongodb"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	revisionsCollectionName = "fleet_config_revisions"

	uuidPattern   = "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$"
	sha256Pattern = "^[0-9a-f]{64}$"
)

// InitializeSchema creates fleet_config_revisions with strict JSON schema
// validation and required unique/cursor indexes idempotently.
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
		revisionsCollectionName,
		revisionCollectionValidator(),
		platformmongo.AutoMigrateEnabled(),
	); err != nil {
		return err
	}
	if _, err := database.Collection(revisionsCollectionName).Indexes().CreateMany(ctx, revisionIndexes()); err != nil {
		return fmt.Errorf("reconcile configuration revision indexes: %w", err)
	}
	return nil
}

func revisionCollectionValidator() bson.M {
	return bson.M{
		"$jsonSchema": bson.M{
			"bsonType":             "object",
			"required":             bson.A{"_id", "sha256", "raw_yaml", "required_components", "source", "status", "created_by", "created_at"},
			"additionalProperties": false,
			"properties": bson.M{
				"_id":      bson.M{"bsonType": "string", "pattern": uuidPattern},
				"sha256":   bson.M{"bsonType": "string", "pattern": sha256Pattern},
				"raw_yaml": bson.M{"bsonType": "string", "minLength": int32(1)},
				"required_components": bson.M{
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
				},
				"source":      bson.M{"bsonType": "string", "enum": bson.A{"RAW_YAML", "COMPOSER"}},
				"status":      bson.M{"bsonType": "string", "enum": bson.A{"VALIDATED"}},
				"name":        bson.M{"bsonType": "string", "minLength": int32(1), "maxLength": int32(128)},
				"description": bson.M{"bsonType": "string"},
				"created_by":  bson.M{"bsonType": "string", "minLength": int32(1)},
				"created_at":  bson.M{"bsonType": "date"},
			},
		},
	}
}

func revisionIndexes() []mongo.IndexModel {
	return []mongo.IndexModel{
		{
			Keys:    bson.D{{Key: "sha256", Value: 1}},
			Options: options.Index().SetName("ix_config_revisions_sha256_unique").SetUnique(true),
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
