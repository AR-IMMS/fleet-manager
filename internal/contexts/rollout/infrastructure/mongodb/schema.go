// Package mongodb implements persistent single-owner Agent assignment storage.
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
	assignmentsCollectionName = "fleet_assignments"

	uuidPattern   = "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$"
	sha256Pattern = "^[0-9a-f]{64}$"
)

// InitializeSchema creates fleet_assignments with strict JSON schema
// validation and required authority/state indexes idempotently.
func InitializeSchema(ctx context.Context, database *mongo.Database) error {
	if ctx == nil {
		return errors.New("rollout schema context is required")
	}
	if database == nil {
		return errors.New("rollout schema database is required")
	}
	validator := assignmentCollectionValidator()
	opts := options.CreateCollection().
		SetValidator(validator).
		SetValidationLevel("strict").
		SetValidationAction("error")

	if err := database.CreateCollection(ctx, assignmentsCollectionName, opts); err != nil {
		var cmdErr mongo.CommandError
		if !errors.As(err, &cmdErr) || cmdErr.Code != 48 {
			if inspectErr := verifyCollectionValidator(ctx, database, assignmentsCollectionName, validator); inspectErr == nil {
				goto ensureIndexes
			}
			return fmt.Errorf("initialize collection %q: %w", assignmentsCollectionName, err)
		}
		if err := verifyCollectionValidator(ctx, database, assignmentsCollectionName, validator); err != nil {
			return err
		}
	}

ensureIndexes:
	if _, err := database.Collection(assignmentsCollectionName).Indexes().CreateMany(ctx, assignmentIndexes()); err != nil {
		return fmt.Errorf("reconcile rollout assignment indexes: %w", err)
	}
	return nil
}

func assignmentCollectionValidator() bson.M {
	return bson.M{
		"$jsonSchema": bson.M{
			"bsonType":             "object",
			"required":             bson.A{"_id", "enrollment_id", "managed_by", "desired_revision_id", "desired_hash", "state", "updated_by", "updated_at"},
			"additionalProperties": false,
			"properties": bson.M{
				"_id":                  bson.M{"bsonType": "string", "pattern": uuidPattern},
				"enrollment_id":        bson.M{"bsonType": "string", "minLength": int32(1)},
				"managed_by":           bson.M{"bsonType": "string", "enum": bson.A{"MANUAL", "DEPLOYMENT", "POLICY"}},
				"owner_id":             bson.M{"bsonType": "string"},
				"desired_revision_id":  bson.M{"bsonType": "string", "pattern": uuidPattern},
				"desired_hash":         bson.M{"bsonType": "string", "pattern": sha256Pattern},
				"previous_revision_id": bson.M{"bsonType": "string", "pattern": uuidPattern},
				"reported_hash":        bson.M{"bsonType": "string", "pattern": sha256Pattern},
				"effective_hash":       bson.M{"bsonType": "string", "pattern": sha256Pattern},
				"state":                bson.M{"bsonType": "string", "enum": bson.A{"DESIRED", "RECEIVED", "APPLYING", "APPLIED", "EFFECTIVE", "FAILED", "CONFLICT"}},
				"last_error":           bson.M{"bsonType": "string", "maxLength": int32(512)},
				"updated_by":           bson.M{"bsonType": "string", "minLength": int32(1)},
				"updated_at":           bson.M{"bsonType": "date"},
				"effective_at":         bson.M{"bsonType": "date"},
			},
		},
	}
}

func assignmentIndexes() []mongo.IndexModel {
	return []mongo.IndexModel{
		{
			Keys:    bson.D{{Key: "managed_by", Value: 1}, {Key: "owner_id", Value: 1}},
			Options: options.Index().SetName("ix_assignments_managed_owner"),
		},
		{
			Keys:    bson.D{{Key: "state", Value: 1}, {Key: "updated_at", Value: -1}},
			Options: options.Index().SetName("ix_assignments_state_updated"),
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
