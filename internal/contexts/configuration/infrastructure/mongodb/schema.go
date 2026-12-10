// Package mongodb implements persistent storage for immutable configuration revisions.
package mongodb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"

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
	validator := revisionCollectionValidator()
	opts := options.CreateCollection().
		SetValidator(validator).
		SetValidationLevel("strict").
		SetValidationAction("error")

	if err := database.CreateCollection(ctx, revisionsCollectionName, opts); err != nil {
		var cmdErr mongo.CommandError
		if !errors.As(err, &cmdErr) || cmdErr.Code != 48 {
			if inspectErr := verifyCollectionValidator(ctx, database, revisionsCollectionName, validator); inspectErr == nil {
				goto ensureIndexes
			}
			return fmt.Errorf("initialize collection %q: %w", revisionsCollectionName, err)
		}
		if err := verifyCollectionValidator(ctx, database, revisionsCollectionName, validator); err != nil {
			return err
		}
	}

ensureIndexes:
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

type collectionMetadata struct {
	Options struct {
		ValidationLevel  string   `bson:"validationLevel"`
		ValidationAction string   `bson:"validationAction"`
		Validator        bson.Raw `bson:"validator"`
	} `bson:"options"`
}

func verifyCollectionValidator(ctx context.Context, database *mongo.Database, name string, expected bson.M) error {
	cursor, err := database.ListCollections(ctx, bson.M{"name": name})
	if err != nil {
		return fmt.Errorf("inspect collection %q validator: %w", name, err)
	}
	defer func() { _ = cursor.Close(ctx) }()

	var docs []collectionMetadata
	if err := cursor.All(ctx, &docs); err != nil {
		return fmt.Errorf("decode collection %q metadata: %w", name, err)
	}
	if len(docs) != 1 {
		return fmt.Errorf("collection %q missing after initialization", name)
	}
	if docs[0].Options.ValidationLevel != "strict" || docs[0].Options.ValidationAction != "error" {
		return fmt.Errorf("collection %q has incompatible validation level/action", name)
	}
	expectedRaw, err := bson.Marshal(expected)
	if err != nil {
		return fmt.Errorf("marshal expected validator for %q: %w", name, err)
	}
	expectedJSON, err := bson.MarshalExtJSON(bson.Raw(expectedRaw), true, false)
	if err != nil {
		return fmt.Errorf("encode expected validator for %q: %w", name, err)
	}
	actualJSON, err := bson.MarshalExtJSON(docs[0].Options.Validator, true, false)
	if err != nil {
		return fmt.Errorf("encode actual validator for %q: %w", name, err)
	}
	var expectedNormalized, actualNormalized map[string]any
	if err := json.Unmarshal(expectedJSON, &expectedNormalized); err != nil {
		return fmt.Errorf("decode expected validator JSON for %q: %w", name, err)
	}
	if err := json.Unmarshal(actualJSON, &actualNormalized); err != nil {
		return fmt.Errorf("decode actual validator JSON for %q: %w", name, err)
	}
	if !reflect.DeepEqual(expectedNormalized, actualNormalized) {
		return fmt.Errorf("collection %q schema validator conflicts with this binary", name)
	}
	return nil
}
