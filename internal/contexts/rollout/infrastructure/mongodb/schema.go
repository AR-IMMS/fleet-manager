// Package mongodb implements persistent single-owner Agent assignment storage.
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
	assignmentsCollectionName       = "fleet_assignments"
	deploymentsCollectionName       = "fleet_deployments"
	deploymentTargetsCollectionName = "fleet_deployment_targets"
	policiesCollectionName          = "fleet_policies"

	uuidPattern   = "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$"
	sha256Pattern = "^[0-9a-f]{64}$"
)

// InitializeSchema creates fleet_assignments, fleet_deployments, fleet_deployment_targets,
// and fleet_policies with strict JSON schema validation and required indexes idempotently.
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
	if err := backfillDeploymentConfigRefs(ctx, database); err != nil {
		return err
	}
	if err := ensureCollection(ctx, database, deploymentTargetsCollectionName, deploymentTargetCollectionValidator(), deploymentTargetIndexes()); err != nil {
		return err
	}
	return ensureCollection(ctx, database, policiesCollectionName, policyCollectionValidator(), policyIndexes())
}

func ensureCollection(ctx context.Context, database *mongo.Database, name string, validator bson.M, indexes []mongo.IndexModel) error {
	if err := platformmongo.EnsureValidatedCollection(ctx, database, name, validator, platformmongo.AutoMigrateEnabled()); err != nil {
		return err
	}
	if _, err := database.Collection(name).Indexes().CreateMany(ctx, indexes); err != nil {
		return fmt.Errorf("reconcile rollout %q indexes: %w", name, err)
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
				"managed_by":           bson.M{"bsonType": "string", "enum": bson.A{"MANUAL", "POLICY"}},
				"owner_id":             bson.M{"bsonType": "string"},
				"desired_revision_id":  bson.M{"bsonType": "string", "pattern": uuidPattern},
				"desired_hash":         bson.M{"bsonType": "string", "pattern": sha256Pattern},
				"previous_revision_id": bson.M{"bsonType": "string", "pattern": uuidPattern},
				"reported_hash":        bson.M{"bsonType": "string", "pattern": sha256Pattern},
				"effective_hash":       bson.M{"bsonType": "string", "pattern": sha256Pattern},
				"reported_status":      bson.M{"bsonType": "string", "enum": bson.A{"UNSET", "APPLYING", "APPLIED", "FAILED"}},
				"reported_healthy":     bson.M{"bsonType": "bool"},
				"state":                bson.M{"bsonType": "string", "enum": bson.A{"PENDING", "CONVERGED", "ERROR"}},
				"last_error":           bson.M{"bsonType": "string", "maxLength": int32(512)},
				"updated_by":           bson.M{"bsonType": "string", "minLength": int32(1)},
				"updated_at":           bson.M{"bsonType": "date"},
				"effective_at":         bson.M{"bsonType": "date"},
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
		"required":             bson.A{"total", "queued", "dispatched", "skipped"},
		"additionalProperties": false,
		"properties": bson.M{
			"total":      bson.M{"bsonType": "int", "minimum": int32(1)},
			"queued":     bson.M{"bsonType": "int", "minimum": int32(0)},
			"dispatched": bson.M{"bsonType": "int", "minimum": int32(0)},
			"skipped":    bson.M{"bsonType": "int", "minimum": int32(0)},
		},
	}
	targetSchema := bson.M{
		"bsonType":             "object",
		"required":             bson.A{"agent_id", "state", "updated_at"},
		"additionalProperties": false,
		"properties": bson.M{
			"agent_id":             bson.M{"bsonType": "string", "pattern": uuidPattern},
			"managed_by":           bson.M{"bsonType": "string", "enum": bson.A{"MANUAL", "POLICY"}},
			"state":                bson.M{"bsonType": "string", "enum": bson.A{"QUEUED", "DISPATCHED", "SKIPPED"}},
			"skip_reason":          bson.M{"bsonType": "string"},
			"previous_revision_id": bson.M{"bsonType": "string", "pattern": uuidPattern},
			"last_error":           bson.M{"bsonType": "string", "maxLength": int32(512)},
			"updated_at":           bson.M{"bsonType": "date"},
		},
	}
	return bson.M{
		"$jsonSchema": bson.M{
			"bsonType":             "object",
			"required":             bson.A{"_id", "idempotency_key", "request_hash", "revision_id", "revision_hash", "force_override", "status", "summary", "created_by", "created_at", "updated_at"},
			"additionalProperties": false,
			"properties": bson.M{
				"_id":                       bson.M{"bsonType": "string", "pattern": uuidPattern},
				"idempotency_key":           bson.M{"bsonType": "string", "minLength": int32(1), "maxLength": int32(128)},
				"request_hash":              bson.M{"bsonType": "string", "pattern": sha256Pattern},
				"config_id":                 bson.M{"bsonType": "string", "pattern": uuidPattern},
				"revision_id":               bson.M{"bsonType": "string", "pattern": uuidPattern},
				"revision_version":          bson.M{"bsonType": bson.A{"int", "long"}, "minimum": int32(1)},
				"revision_hash":             bson.M{"bsonType": "string", "pattern": sha256Pattern},
				"force_override":            bson.M{"bsonType": "bool"},
				"status":                    bson.M{"bsonType": "string", "enum": bson.A{"IN_PROGRESS", "COMPLETED", "COMPLETED_WITH_FAILURES", "SCHEDULED", "PAUSED", "ROLLED_BACK", "CANCELLED"}},
				"strategy":                  bson.M{"bsonType": "string", "maxLength": int32(32)},
				"canary_percent":            bson.M{"bsonType": bson.A{"int", "long"}, "minimum": int32(0), "maximum": int32(100)},
				"wave_size":                 bson.M{"bsonType": bson.A{"int", "long"}, "minimum": int32(0)},
				"failure_threshold_percent": bson.M{"bsonType": bson.A{"int", "long"}, "minimum": int32(0), "maximum": int32(100)},
				"auto_rollback":             bson.M{"bsonType": "bool"},
				"scheduled_at":              bson.M{"bsonType": "date"},
				"current_wave":              bson.M{"bsonType": bson.A{"int", "long"}, "minimum": int32(0)},
				"total_waves":               bson.M{"bsonType": bson.A{"int", "long"}, "minimum": int32(1)},
				"paused_reason":             bson.M{"bsonType": "string", "maxLength": int32(512)},
				"targets":                   bson.M{"bsonType": "array", "minItems": int32(1), "items": targetSchema},
				"summary":                   summarySchema,
				"created_by":                bson.M{"bsonType": "string", "minLength": int32(1)},
				"created_at":                bson.M{"bsonType": "date"},
				"updated_at":                bson.M{"bsonType": "date"},
			},
		},
	}
}

func deploymentTargetCollectionValidator() bson.M {
	return bson.M{
		"$jsonSchema": bson.M{
			"bsonType":             "object",
			"required":             bson.A{"_id", "deployment_id", "agent_id", "state", "updated_at"},
			"additionalProperties": false,
			"properties": bson.M{
				"_id":                  bson.M{"bsonType": "string", "minLength": int32(1)},
				"deployment_id":        bson.M{"bsonType": "string", "pattern": uuidPattern},
				"agent_id":             bson.M{"bsonType": "string", "pattern": uuidPattern},
				"managed_by":           bson.M{"bsonType": "string", "enum": bson.A{"MANUAL", "POLICY"}},
				"state":                bson.M{"bsonType": "string", "enum": bson.A{"QUEUED", "DISPATCHED", "SKIPPED"}},
				"skip_reason":          bson.M{"bsonType": "string"},
				"previous_revision_id": bson.M{"bsonType": "string", "pattern": uuidPattern},
				"last_error":           bson.M{"bsonType": "string", "maxLength": int32(512)},
				"wave_index":           bson.M{"bsonType": bson.A{"int", "long"}, "minimum": int32(0)},
				"updated_at":           bson.M{"bsonType": "date"},
			},
		},
	}
}

func deploymentTargetIndexes() []mongo.IndexModel {
	return []mongo.IndexModel{
		{
			Keys:    bson.D{{Key: "deployment_id", Value: 1}, {Key: "agent_id", Value: 1}},
			Options: options.Index().SetName("ux_deployment_targets_dep_agent").SetUnique(true),
		},
		{
			Keys:    bson.D{{Key: "deployment_id", Value: 1}, {Key: "state", Value: 1}},
			Options: options.Index().SetName("ix_deployment_targets_dep_state"),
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
			Keys:    bson.D{{Key: "config_id", Value: 1}, {Key: "created_at", Value: -1}, {Key: "_id", Value: -1}},
			Options: options.Index().SetName("ix_deployments_config_created"),
		},
		{
			Keys:    bson.D{{Key: "revision_id", Value: 1}, {Key: "created_at", Value: -1}, {Key: "_id", Value: -1}},
			Options: options.Index().SetName("ix_deployments_revision_created"),
		},
	}
}

func backfillDeploymentConfigRefs(ctx context.Context, database *mongo.Database) error {
	depCol := database.Collection(deploymentsCollectionName)
	revCol := database.Collection("fleet_config_revisions")
	cursor, err := depCol.Find(
		ctx,
		bson.M{"config_id": bson.M{"$exists": false}},
		options.Find().SetProjection(bson.M{"_id": 1, "revision_id": 1}),
	)
	if err != nil {
		return fmt.Errorf("query deployments missing config_id: %w", err)
	}
	defer func() { _ = cursor.Close(ctx) }()

	var pending []struct {
		ID         string `bson:"_id"`
		RevisionID string `bson:"revision_id"`
	}
	if err := cursor.All(ctx, &pending); err != nil {
		return fmt.Errorf("decode deployments missing config_id: %w", err)
	}
	for _, item := range pending {
		var rev struct {
			ConfigID string `bson:"config_id"`
			Version  int32  `bson:"version"`
		}
		err := revCol.FindOne(
			ctx,
			bson.M{"_id": item.RevisionID},
			options.FindOne().SetProjection(bson.M{"config_id": 1, "version": 1}),
		).Decode(&rev)
		if err != nil || rev.ConfigID == "" {
			continue
		}
		ver := rev.Version
		if ver < 1 {
			ver = 1
		}
		if _, err := depCol.UpdateOne(ctx, bson.M{"_id": item.ID}, bson.M{"$set": bson.M{"config_id": rev.ConfigID, "revision_version": ver}}); err != nil {
			return fmt.Errorf("backfill deployment %q config_id: %w", item.ID, err)
		}
	}
	return nil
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
				"selector":            bson.M{"bsonType": "object", "minProperties": int32(0), "maxProperties": int32(16), "additionalProperties": bson.M{"bsonType": "string", "minLength": int32(1)}},
				"selector_cel":        bson.M{"bsonType": "string", "maxLength": int32(512)},
				"priority":            bson.M{"bsonType": bson.A{"int", "long"}, "minimum": int32(-1000), "maximum": int32(10000)},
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
