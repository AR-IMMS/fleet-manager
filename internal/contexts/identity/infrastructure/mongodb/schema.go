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
	opts := options.CreateCollection().
		SetValidator(spec.validator).
		SetValidationLevel("strict").
		SetValidationAction("error")
	err := database.CreateCollection(ctx, spec.name, opts)
	if err == nil {
		return nil
	}
	var cmdErr mongo.CommandError
	if !errors.As(err, &cmdErr) || cmdErr.Code != 48 {
		// Fall through to verify whether a concurrent creator just initialized it;
		// any other failure will be surfaced by inspectCollectionOptions.
		if inspectErr := verifyCollectionValidator(ctx, database, spec); inspectErr == nil {
			return nil
		}
		return fmt.Errorf("initialize validated collection %q: %w", spec.name, err)
	}
	return verifyCollectionValidator(ctx, database, spec)
}

type collectionMetadata struct {
	Options struct {
		ValidationLevel  string   `bson:"validationLevel"`
		ValidationAction string   `bson:"validationAction"`
		Validator        bson.Raw `bson:"validator"`
	} `bson:"options"`
}

func verifyCollectionValidator(ctx context.Context, database *mongo.Database, spec collectionValidatorSpec) error {
	cursor, err := database.ListCollections(ctx, bson.M{"name": spec.name})
	if err != nil {
		return fmt.Errorf("inspect collection %q validator: %w", spec.name, err)
	}
	defer func() { _ = cursor.Close(ctx) }()

	var docs []collectionMetadata
	if err := cursor.All(ctx, &docs); err != nil {
		return fmt.Errorf("decode collection %q metadata: %w", spec.name, err)
	}
	if len(docs) != 1 {
		return fmt.Errorf("collection %q missing after initialization", spec.name)
	}
	if len(docs[0].Options.Validator) == 0 && docs[0].Options.ValidationLevel == "" {
		return fmt.Errorf("collection %q is missing strict schema validation options", spec.name)
	}
	if docs[0].Options.ValidationLevel != "strict" || docs[0].Options.ValidationAction != "error" {
		return fmt.Errorf("collection %q has incompatible validation level/action", spec.name)
	}
	expectedRaw, err := bson.Marshal(spec.validator)
	if err != nil {
		return fmt.Errorf("marshal expected validator for %q: %w", spec.name, err)
	}
	expectedJSON, err := bson.MarshalExtJSON(bson.Raw(expectedRaw), true, false)
	if err != nil {
		return fmt.Errorf("encode expected validator for %q: %w", spec.name, err)
	}
	actualJSON, err := bson.MarshalExtJSON(docs[0].Options.Validator, true, false)
	if err != nil {
		return fmt.Errorf("encode actual validator for %q: %w", spec.name, err)
	}
	var expectedNormalized, actualNormalized map[string]any
	if err := json.Unmarshal(expectedJSON, &expectedNormalized); err != nil {
		return fmt.Errorf("decode expected validator JSON for %q: %w", spec.name, err)
	}
	if err := json.Unmarshal(actualJSON, &actualNormalized); err != nil {
		return fmt.Errorf("decode actual validator JSON for %q: %w", spec.name, err)
	}
	if !reflect.DeepEqual(expectedNormalized, actualNormalized) {
		return fmt.Errorf("collection %q schema validator conflicts with this binary", spec.name)
	}
	return nil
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
	if _, err := database.Collection(agentsCollectionName).Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys: bson.D{{Key: "last_seen_at", Value: -1}}, Options: options.Index().SetName("last_seen_at_-1"),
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
		{Keys: bson.D{{Key: "operation_id", Value: 1}}, Options: options.Index().SetName("operation_id_1").SetUnique(true)},
		{Keys: bson.D{{Key: "core_principal_id", Value: 1}, {Key: "idempotency_hash", Value: 1}}, Options: options.Index().SetName("core_principal_id_1_idempotency_hash_1").SetUnique(true).SetPartialFilterExpression(bson.M{"core_principal_id": bson.M{"$type": "string"}})},
		{Keys: bson.D{{Key: "invitation_id", Value: 1}}, Options: options.Index().SetName("invitation_id_1").SetUnique(true)},
		{Keys: bson.D{{Key: "token_hash", Value: 1}}, Options: options.Index().SetName("token_hash_1").SetUnique(true)},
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
	if _, err := database.Collection(gateOperationsName).Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "node_id", Value: 1}, {Key: "operation_id", Value: 1}},
		Options: options.Index().SetName("node_id_1_operation_id_1"),
	}); err != nil {
		return fmt.Errorf("reconcile enrollment gate operation indexes: %w", err)
	}
	if _, err := database.Collection(enrollmentOutboxName).Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys: bson.D{{Key: "available_at", Value: 1}, {Key: "_id", Value: 1}}, Options: options.Index().SetName("pending_delivery_1"),
	}); err != nil {
		return fmt.Errorf("reconcile enrollment outbox indexes: %w", err)
	}
	return nil
}
