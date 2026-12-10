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
	deploymentsCollectionName = "fleet_deployments"
	policiesCollectionName    = "fleet_policies"

	uuidPattern   = "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$"
	sha256Pattern = "^[0-9a-f]{64}$"
)

// InitializeSchema creates fleet_assignments, fleet_deployments, and fleet_policies with strict JSON schema
// validation and required authority/state/idempotency/policy indexes idempotently.
func InitializeSchema(ctx context.Context, database *mongo.Database) error {
	if ctx == nil {
		return errors.New("rollout schema context is required")
	}
	if database == nil {
		return errors.New("rollout schema database is required")
	}
	if err := ensureCollection(ctx, database, assignmentsCollectionName, assignmentCollectionValidator(), assignmentIndexes()); err != nil {
		return err
	}
	if err := ensureCollection(ctx, database, deploymentsCollectionName, deploymentCollectionValidator(), deploymentIndexes()); err != nil {
		return err
	}
	return ensureCollection(ctx, database, policiesCollectionName, policyCollectionValidator(), policyIndexes())
}

func ensureCollection(ctx context.Context, database *mongo.Database, name string, validator bson.M, indexes []mongo.IndexModel) error {
	opts := options.CreateCollection().
		SetValidator(validator).
		SetValidationLevel("strict").
		SetValidationAction("error")

	if err := database.CreateCollection(ctx, name, opts); err != nil {
		var cmdErr mongo.CommandError
		if !errors.As(err, &cmdErr) || cmdErr.Code != 48 {
			if inspectErr := verifyCollectionValidator(ctx, database, name, validator); inspectErr == nil {
				goto ensureIndexes
			}
			return fmt.Errorf("initialize collection %q: %w", name, err)
		}
		if err := verifyCollectionValidator(ctx, database, name, validator); err != nil {
			if name == assignmentsCollectionName {
				// Safe additive collMod upgrade from prior assignment validators -> current validator.
				for _, prior := range legacyAssignmentCollectionValidators() {
					if priorErr := verifyCollectionValidator(ctx, database, name, prior); priorErr == nil {
						if modErr := applyCollectionMod(ctx, database, name, validator); modErr != nil {
							return modErr
						}
						if reverifyErr := verifyCollectionValidator(ctx, database, name, validator); reverifyErr != nil {
							return reverifyErr
						}
						goto ensureIndexes
					}
				}
			}
			return err
		}
	}

ensureIndexes:
	if _, err := database.Collection(name).Indexes().CreateMany(ctx, indexes); err != nil {
		return fmt.Errorf("reconcile rollout %q indexes: %w", name, err)
	}
	return nil
}

func applyCollectionMod(ctx context.Context, database *mongo.Database, name string, validator bson.M) error {
	cmd := bson.D{
		{Key: "collMod", Value: name},
		{Key: "validator", Value: validator},
		{Key: "validationLevel", Value: "strict"},
		{Key: "validationAction", Value: "error"},
	}
	if err := database.RunCommand(ctx, cmd).Err(); err != nil {
		return fmt.Errorf("upgrade collection %q validator via collMod: %w", name, err)
	}
	return nil
}

func legacyAssignmentCollectionValidators() []bson.M {
	return []bson.M{
		legacyAssignmentCollectionValidator(),
		legacyBatch7AssignmentCollectionValidator(),
	}
}

func legacyAssignmentCollectionValidator() bson.M {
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

func legacyBatch7AssignmentCollectionValidator() bson.M {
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
				"state":                bson.M{"bsonType": "string", "enum": bson.A{"DESIRED", "RECEIVED", "APPLYING", "APPLIED", "EFFECTIVE", "FAILED", "CONFLICT", "DRIFT_RECONCILE_HALTED"}},
				"last_error":           bson.M{"bsonType": "string", "maxLength": int32(512)},
				"updated_by":           bson.M{"bsonType": "string", "minLength": int32(1)},
				"updated_at":           bson.M{"bsonType": "date"},
				"effective_at":         bson.M{"bsonType": "date"},
				"drift_failures":       bson.M{"bsonType": "int", "minimum": int32(0)},
				"last_drift_at":        bson.M{"bsonType": "date"},
			},
		},
	}
}

func assignmentCollectionValidator() bson.M {
	return bson.M{
		"$jsonSchema": bson.M{
			"bsonType":             "object",
			"required":             bson.A{"_id", "enrollment_id", "managed_by", "state", "updated_by", "updated_at"},
			"additionalProperties": false,
			"anyOf": bson.A{
				bson.M{
					"properties": bson.M{
						"state": bson.M{"enum": bson.A{"CONFLICT"}},
					},
				},
				bson.M{
					"required": bson.A{"desired_revision_id", "desired_hash"},
				},
			},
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
				"state":                bson.M{"bsonType": "string", "enum": bson.A{"DESIRED", "RECEIVED", "APPLYING", "APPLIED", "EFFECTIVE", "FAILED", "CONFLICT", "DRIFT_RECONCILE_HALTED"}},
				"last_error":           bson.M{"bsonType": "string", "maxLength": int32(512)},
				"updated_by":           bson.M{"bsonType": "string", "minLength": int32(1)},
				"updated_at":           bson.M{"bsonType": "date"},
				"effective_at":         bson.M{"bsonType": "date"},
				"drift_failures":       bson.M{"bsonType": "int", "minimum": int32(0)},
				"last_drift_at":        bson.M{"bsonType": "date"},
				"version":              bson.M{"bsonType": bson.A{"int", "long"}, "minimum": int32(0)},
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
		{
			Keys:    bson.D{{Key: "_id", Value: 1}, {Key: "enrollment_id", Value: 1}, {Key: "state", Value: 1}},
			Options: options.Index().SetName("ix_assignments_agent_enrollment_state"),
		},
	}
}

func deploymentCollectionValidator() bson.M {
	summarySchema := bson.M{
		"bsonType":             "object",
		"required":             bson.A{"total", "pending_offline", "in_progress", "effective", "failed", "skipped"},
		"additionalProperties": false,
		"properties": bson.M{
			"total":           bson.M{"bsonType": "int", "minimum": int32(1)},
			"pending_offline": bson.M{"bsonType": "int", "minimum": int32(0)},
			"in_progress":     bson.M{"bsonType": "int", "minimum": int32(0)},
			"effective":       bson.M{"bsonType": "int", "minimum": int32(0)},
			"failed":          bson.M{"bsonType": "int", "minimum": int32(0)},
			"skipped":         bson.M{"bsonType": "int", "minimum": int32(0)},
		},
	}
	targetSchema := bson.M{
		"bsonType":             "object",
		"required":             bson.A{"agent_id", "state", "updated_at"},
		"additionalProperties": false,
		"properties": bson.M{
			"agent_id":             bson.M{"bsonType": "string", "pattern": uuidPattern},
			"managed_by":           bson.M{"bsonType": "string", "enum": bson.A{"MANUAL", "DEPLOYMENT", "POLICY"}},
			"state":                bson.M{"bsonType": "string", "enum": bson.A{"PENDING_OFFLINE", "IN_PROGRESS", "EFFECTIVE", "FAILED", "SKIPPED"}},
			"skip_reason":          bson.M{"bsonType": "string"},
			"previous_revision_id": bson.M{"bsonType": "string", "pattern": uuidPattern},
			"last_error":           bson.M{"bsonType": "string", "maxLength": int32(512)},
			"updated_at":           bson.M{"bsonType": "date"},
		},
	}
	return bson.M{
		"$jsonSchema": bson.M{
			"bsonType":             "object",
			"required":             bson.A{"_id", "idempotency_key", "request_hash", "revision_id", "revision_hash", "force_override", "status", "targets", "summary", "created_by", "created_at", "updated_at"},
			"additionalProperties": false,
			"properties": bson.M{
				"_id":             bson.M{"bsonType": "string", "pattern": uuidPattern},
				"idempotency_key": bson.M{"bsonType": "string", "minLength": int32(1), "maxLength": int32(128)},
				"request_hash":    bson.M{"bsonType": "string", "pattern": sha256Pattern},
				"revision_id":     bson.M{"bsonType": "string", "pattern": uuidPattern},
				"revision_hash":   bson.M{"bsonType": "string", "pattern": sha256Pattern},
				"force_override":  bson.M{"bsonType": "bool"},
				"status":          bson.M{"bsonType": "string", "enum": bson.A{"IN_PROGRESS", "COMPLETED", "COMPLETED_WITH_FAILURES"}},
				"targets":         bson.M{"bsonType": "array", "minItems": int32(1), "items": targetSchema},
				"summary":         summarySchema,
				"created_by":      bson.M{"bsonType": "string", "minLength": int32(1)},
				"created_at":      bson.M{"bsonType": "date"},
				"updated_at":      bson.M{"bsonType": "date"},
			},
		},
	}
}

func deploymentIndexes() []mongo.IndexModel {
	return []mongo.IndexModel{
		{
			Keys:    bson.D{{Key: "idempotency_key", Value: 1}},
			Options: options.Index().SetName("ux_deployments_idempotency_key").SetUnique(true),
		},
		{
			Keys:    bson.D{{Key: "created_at", Value: -1}, {Key: "_id", Value: -1}},
			Options: options.Index().SetName("ix_deployments_created_at"),
		},
		{
			Keys:    bson.D{{Key: "status", Value: 1}, {Key: "created_at", Value: -1}, {Key: "_id", Value: -1}},
			Options: options.Index().SetName("ix_deployments_status_created"),
		},
		{
			Keys:    bson.D{{Key: "targets.agent_id", Value: 1}, {Key: "targets.state", Value: 1}},
			Options: options.Index().SetName("ix_deployments_target_agent_state"),
		},
	}
}

func policyCollectionValidator() bson.M {
	return bson.M{
		"$jsonSchema": bson.M{
			"bsonType":             "object",
			"required":             bson.A{"_id", "name", "selector", "desired_revision_id", "enabled", "created_by", "created_at", "updated_at"},
			"additionalProperties": false,
			"properties": bson.M{
				"_id":                 bson.M{"bsonType": "string", "pattern": uuidPattern},
				"name":                bson.M{"bsonType": "string", "minLength": int32(1), "maxLength": int32(128)},
				"selector":            bson.M{"bsonType": "object", "minProperties": int32(1), "maxProperties": int32(16), "additionalProperties": bson.M{"bsonType": "string", "minLength": int32(1)}},
				"desired_revision_id": bson.M{"bsonType": "string", "pattern": uuidPattern},
				"enabled":             bson.M{"bsonType": "bool"},
				"created_by":          bson.M{"bsonType": "string", "minLength": int32(1)},
				"created_at":          bson.M{"bsonType": "date"},
				"updated_at":          bson.M{"bsonType": "date"},
			},
		},
	}
}

func policyIndexes() []mongo.IndexModel {
	return []mongo.IndexModel{
		{
			Keys:    bson.D{{Key: "name", Value: 1}},
			Options: options.Index().SetName("ux_policies_name").SetUnique(true),
		},
		{
			Keys:    bson.D{{Key: "enabled", Value: 1}, {Key: "updated_at", Value: -1}, {Key: "_id", Value: -1}},
			Options: options.Index().SetName("ix_policies_enabled_updated"),
		},
		{
			Keys:    bson.D{{Key: "desired_revision_id", Value: 1}},
			Options: options.Index().SetName("ix_policies_desired_revision"),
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
