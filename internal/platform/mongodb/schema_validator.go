package mongodb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const schemaMigrationsCollectionName = "fleet_schema_migrations"

type collectionMetadata struct {
	Options struct {
		ValidationLevel  string   `bson:"validationLevel"`
		ValidationAction string   `bson:"validationAction"`
		Validator        bson.Raw `bson:"validator"`
	} `bson:"options"`
}

// AutoMigrateEnabled reports whether strict collection validators should be
// automatically reconciled via collMod on startup (default true unless
// FLEET_SCHEMA_AUTO_MIGRATE=false).
func AutoMigrateEnabled() bool {
	val := strings.TrimSpace(os.Getenv("FLEET_SCHEMA_AUTO_MIGRATE"))
	return !strings.EqualFold(val, "false")
}

// EnsureValidatedCollection idempotently creates a MongoDB collection with a
// strict JSON schema validator. If the collection already exists with a strict
// validator that differs from expected and autoMigrate is true, it applies
// collMod and records the updated validator hash in fleet_schema_migrations.
// Collections created without any validator still fail closed.
func EnsureValidatedCollection(
	ctx context.Context,
	database *mongo.Database,
	name string,
	validator bson.M,
	autoMigrate bool,
) error {
	if ctx == nil {
		return errors.New("schema context is required")
	}
	if database == nil {
		return errors.New("schema database is required")
	}
	opts := options.CreateCollection().
		SetValidator(validator).
		SetValidationLevel("strict").
		SetValidationAction("error")

	err := database.CreateCollection(ctx, name, opts)
	if err == nil {
		return nil
	}
	var cmdErr mongo.CommandError
	if !errors.As(err, &cmdErr) || cmdErr.Code != 48 {
		if inspectErr := reconcileCollectionValidator(ctx, database, name, validator, autoMigrate); inspectErr == nil {
			return nil
		}
		return fmt.Errorf("initialize collection %q: %w", name, err)
	}
	return reconcileCollectionValidator(ctx, database, name, validator, autoMigrate)
}

func reconcileCollectionValidator(
	ctx context.Context,
	database *mongo.Database,
	name string,
	expected bson.M,
	autoMigrate bool,
) error {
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
	if len(docs[0].Options.Validator) == 0 && docs[0].Options.ValidationLevel == "" {
		return fmt.Errorf("collection %q is missing strict schema validation options", name)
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
	if reflect.DeepEqual(expectedNormalized, actualNormalized) {
		return nil
	}
	if !autoMigrate {
		return fmt.Errorf("collection %q schema validator conflicts with this binary; set FLEET_SCHEMA_AUTO_MIGRATE=true to reconcile", name)
	}

	cmd := bson.D{
		{Key: "collMod", Value: name},
		{Key: "validator", Value: expected},
		{Key: "validationLevel", Value: "strict"},
		{Key: "validationAction", Value: "error"},
	}
	if err := database.RunCommand(ctx, cmd).Err(); err != nil {
		return fmt.Errorf("migrate collection %q validator via collMod: %w", name, err)
	}
	sum := sha256.Sum256(expectedJSON)
	_, err = database.Collection(schemaMigrationsCollectionName).UpdateOne(
		ctx,
		bson.M{"_id": name},
		bson.M{
			"$set": bson.M{
				"validator_sha256": hex.EncodeToString(sum[:]),
				"updated_at":       time.Now().UTC(),
			},
		},
		options.UpdateOne().SetUpsert(true),
	)
	if err != nil {
		return fmt.Errorf("record schema migration for %q: %w", name, err)
	}
	return nil
}
