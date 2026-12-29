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
	agentsCollectionName      = "identity_agents"
	enrollmentsCollectionName = "identity_enrollments"
	credentialsCollectionName = "identity_credentials"

	legacyInstallationsCollectionName = "identity_installations"
	legacyMigrationsCollectionName    = "identity_schema_migrations"
)

// InitializeSchema creates required G01.1 identity collections, strict JSON
// schema validators, and unique/partial indexes idempotently. It fails closed
// without mutating or dropping data if legacy collections or conflicting
// definitions are present.
func InitializeSchema(ctx context.Context, database *mongo.Database) error {
	if ctx == nil {
		return errors.New("identity schema context is required")
	}
	if database == nil {
		return errors.New("identity schema database is required")
	}
	if err := rejectLegacyCollections(ctx, database); err != nil {
		return err
	}
	for _, spec := range coreCollectionSpecs() {
		if err := ensureValidatedCollection(ctx, database, spec); err != nil {
			return err
		}
	}
	for _, name := range supportCollectionNames() {
		if err := ensureCollection(ctx, database, name); err != nil {
			return err
		}
	}
	return ensureAllIndexes(ctx, database)
}

func rejectLegacyCollections(ctx context.Context, database *mongo.Database) error {
	names, err := database.ListCollectionNames(ctx, bson.D{})
	if err != nil {
		return fmt.Errorf("inspect existing identity collections: %w", err)
	}
	for _, name := range names {
		if name == legacyInstallationsCollectionName || name == legacyMigrationsCollectionName {
			return fmt.Errorf("incompatible legacy collection %q detected; clean database cutover required", name)
		}
	}
	return nil
}

func ensureValidatedCollection(ctx context.Context, database *mongo.Database, spec collectionValidatorSpec) error {
	return platformmongo.EnsureValidatedCollection(ctx, database, spec.name, spec.validator, platformmongo.AutoMigrateEnabled())
}

func ensureCollection(ctx context.Context, database *mongo.Database, name string) error {
	if err := database.CreateCollection(ctx, name); err == nil {
		return nil
	}
	names, err := database.ListCollectionNames(ctx, bson.M{"name": name}, options.ListCollections().SetNameOnly(true))
	if err != nil || len(names) != 1 {
		return fmt.Errorf("initialize collection %q", name)
	}
	return nil
}

func ensureAllIndexes(ctx context.Context, database *mongo.Database) error {
	if _, err := database.Collection(agentsCollectionName).Indexes().CreateMany(ctx, []mongo.IndexModel{
		{
			Keys: bson.D{{Key: "last_seen_at", Value: -1}}, Options: options.Index().SetName("last_seen_at_-1"),
		},
		{
			Keys:    bson.D{{Key: "lifecycle_status", Value: 1}, {Key: "last_seen_at", Value: 1}},
			Options: options.Index().SetName("lifecycle_status_1_last_seen_at_1"),
		},
	}); err != nil {
		return fmt.Errorf("reconcile agent indexes: %w", err)
	}
	if _, err := database.Collection(enrollmentsCollectionName).Indexes().CreateMany(ctx, enrollmentIndexes()); err != nil {
		return fmt.Errorf("reconcile enrollment indexes: %w", err)
	}
	if _, err := database.Collection(credentialsCollectionName).Indexes().CreateMany(ctx, credentialIndexes()); err != nil {
		return fmt.Errorf("reconcile credential indexes: %w", err)
	}
	if _, err := database.Collection(invitationsCollectionName).Indexes().CreateMany(ctx, []mongo.IndexModel{
		{Keys: bson.D{{Key: "core_principal_id", Value: 1}, {Key: "idempotency_hash", Value: 1}}, Options: options.Index().SetName("core_principal_id_1_idempotency_hash_1").SetUnique(true).SetPartialFilterExpression(bson.M{"core_principal_id": bson.M{"$type": "string"}})},
		{Keys: bson.D{{Key: "invitation_id", Value: 1}}, Options: options.Index().SetName("invitation_id_1").SetUnique(true)},
		{Keys: bson.D{{Key: "token_hash", Value: 1}}, Options: options.Index().SetName("token_hash_1").SetUnique(true)},
		{Keys: bson.D{{Key: "node_id", Value: 1}, {Key: "status", Value: 1}}, Options: options.Index().SetName("node_id_1_status_1")},
		{Keys: bson.D{{Key: "status", Value: 1}, {Key: "expires_at", Value: 1}}, Options: options.Index().SetName("status_1_expires_at_1")},
	}); err != nil {
		return fmt.Errorf("reconcile invitation indexes: %w", err)
	}
	if _, err := database.Collection(attemptsCollectionName).Indexes().CreateMany(ctx, []mongo.IndexModel{
		{Keys: bson.D{{Key: "attempt_id", Value: 1}}, Options: options.Index().SetName("attempt_id_1").SetUnique(true)},
		{Keys: bson.D{{Key: "agent_id", Value: 1}}, Options: options.Index().SetName("agent_id_history_1")},
		{Keys: bson.D{{Key: "expires_at", Value: 1}}, Options: options.Index().SetName("expires_at_1").SetExpireAfterSeconds(0)},
	}); err != nil {
		return fmt.Errorf("reconcile enrollment attempt indexes: %w", err)
	}
	if _, err := database.Collection(invitationEscrowName).Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys: bson.D{{Key: "expires_at", Value: 1}}, Options: options.Index().SetName("expires_at_1").SetExpireAfterSeconds(0),
	}); err != nil {
		return fmt.Errorf("reconcile invitation escrow indexes: %w", err)
	}
	if _, err := database.Collection(uninstallOutboxCollectionName).Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys: bson.D{{Key: "published_at", Value: 1}, {Key: "occurred_at", Value: 1}}, Options: options.Index().SetName("published_at_1_occurred_at_1"),
	}); err != nil {
		return fmt.Errorf("reconcile uninstall outbox indexes: %w", err)
	}
	return nil
}
