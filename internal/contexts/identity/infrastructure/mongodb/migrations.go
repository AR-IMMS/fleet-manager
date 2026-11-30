package mongodb

import (
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	migrationsCollectionName      = "identity_schema_migrations"
	identityBaselineMigrationID   = "identity-installations-v1"
	identityBaselineMigrationHash = "f83499150e04c4cbab315a6758942c8a3fb7497252101198c0ff25b17f789e43"
	enrollmentOutboxMigrationID   = "identity-enrollment-outbox-v1"
	enrollmentOutboxMigrationHash = "2d6d0cc6fca0605c1d40e8c063c1292cee61479a5eecf6b6e8e678e9e566218f"
	enrollmentMigrationID         = "identity-enrollment-v1"
	enrollmentMigrationHash       = "786c511bf053b86d2a4cba5e32ab77457fb2418c3adbf3dfa48fcfd3d5151b00"
)

type migrationRecord struct {
	ID        string    `bson:"_id"`
	Checksum  string    `bson:"checksum"`
	AppliedAt time.Time `bson:"applied_at"`
}

// Migrate applies immutable versioned identity schema migrations and records
// each successful version. Index reconciliation is deliberately separate.
func Migrate(ctx context.Context, database *mongo.Database) error {
	if database == nil {
		return errors.New("identity migration database is required")
	}
	if err := ensureCollection(ctx, database, migrationsCollectionName); err != nil {
		return errors.New("identity migration history unavailable")
	}
	if err := validateMigrationHistory(ctx, database); err != nil {
		return err
	}
	if err := applyMigration(ctx, database, identityBaselineMigrationID, identityBaselineMigrationHash, []string{collectionName}); err != nil {
		return err
	}
	if err := applyMigration(ctx, database, enrollmentMigrationID, enrollmentMigrationHash, []string{
		invitationsCollectionName, invitationEscrowName, attemptsCollectionName, gatesCollectionName, gateOperationsName,
	}); err != nil {
		return err
	}
	return applyMigration(ctx, database, enrollmentOutboxMigrationID, enrollmentOutboxMigrationHash, []string{enrollmentOutboxName})
}

// EnsureIndexes reconciles the indexes required by the identity verifier on
// every startup, independently of the versioned migration history.
func EnsureIndexes(ctx context.Context, database *mongo.Database) error {
	if database == nil {
		return errors.New("identity index database is required")
	}
	collection := database.Collection(collectionName)
	// Legacy records have no scope. Set it before replacing the agent-wide
	// uniqueness constraint with one credential per Agent and scope.
	if _, err := collection.UpdateMany(ctx, bson.M{"scope": bson.M{"$exists": false}}, bson.M{"$set": bson.M{"scope": "opamp.connect"}}); err != nil {
		return errors.New("identity credential scope migration unavailable")
	}
	_, err := collection.Indexes().CreateMany(ctx, identityIndexes())
	if err != nil {
		return errors.New("identity verifier indexes unavailable")
	}
	for _, name := range []string{"agent_id_1", "agent_id_1_scope_1", "node_id_1", "instance_uid_1"} {
		if err := dropNamedIndex(ctx, collection, name); err != nil {
			return errors.New("legacy identity index replacement unavailable")
		}
	}
	return EnsureEnrollmentIndexes(ctx, database)
}

func dropNamedIndex(ctx context.Context, collection *mongo.Collection, name string) error {
	cursor, err := collection.Indexes().List(ctx)
	if err != nil {
		return errors.New("identity index inventory unavailable")
	}
	defer func() { _ = cursor.Close(ctx) }()
	var indexes []struct {
		Name string `bson:"name"`
	}
	if err := cursor.All(ctx, &indexes); err != nil {
		return errors.New("identity index inventory unavailable")
	}
	for _, index := range indexes {
		if index.Name != name {
			continue
		}
		if err := collection.Indexes().DropOne(ctx, index.Name); err != nil {
			// Concurrent startup may have removed it after the inventory read.
			var commandErr mongo.CommandError
			if !errors.As(err, &commandErr) || commandErr.Code != 27 {
				return errors.New("legacy index removal unavailable")
			}
		}
		break
	}
	return nil
}

func applyMigration(ctx context.Context, database *mongo.Database, migrationID, checksum string, collectionNames []string) error {
	collection := database.Collection(migrationsCollectionName)
	var applied migrationRecord
	err := collection.FindOne(ctx, bson.M{"_id": migrationID}).Decode(&applied)
	if err == nil {
		return validateMigrationRecord(applied, checksum)
	}
	if !errors.Is(err, mongo.ErrNoDocuments) {
		return errors.New("identity migration history unavailable")
	}

	// This baseline migration only ensures the identity collection exists, so
	// concurrent first starts and retry after interruption are safe.
	for _, name := range collectionNames {
		if err := ensureCollection(ctx, database, name); err != nil {
			return errors.New("identity schema migration failed")
		}
	}
	record := migrationRecord{
		ID: migrationID, Checksum: checksum,
		AppliedAt: time.Now().UTC(),
	}
	if _, err := collection.InsertOne(ctx, record); err != nil {
		if !mongo.IsDuplicateKeyError(err) {
			return errors.New("identity migration history unavailable")
		}
		var concurrentRecord migrationRecord
		if readErr := collection.FindOne(ctx, bson.M{"_id": migrationID}).Decode(&concurrentRecord); readErr != nil {
			return errors.New("identity migration history unavailable")
		}
		return validateMigrationRecord(concurrentRecord, checksum)
	}
	return nil
}

func validateMigrationHistory(ctx context.Context, database *mongo.Database) error {
	cursor, err := database.Collection(migrationsCollectionName).Find(ctx, bson.D{})
	if err != nil {
		return errors.New("identity migration history unavailable")
	}
	defer func() { _ = cursor.Close(ctx) }()
	for cursor.Next(ctx) {
		var record migrationRecord
		if err := cursor.Decode(&record); err != nil {
			return errors.New("identity migration history invalid")
		}
		checksum, ok := knownMigrationChecksum(record.ID)
		if !ok {
			return errors.New("identity migration history contains an unknown version")
		}
		if err := validateMigrationRecord(record, checksum); err != nil {
			return err
		}
	}
	if err := cursor.Err(); err != nil {
		return errors.New("identity migration history unavailable")
	}
	return nil
}

func validateMigrationRecord(record migrationRecord, checksum string) error {
	if record.Checksum != checksum || record.AppliedAt.IsZero() {
		return errors.New("identity migration history conflicts with this binary")
	}
	return nil
}

func knownMigrationChecksum(id string) (string, bool) {
	switch id {
	case identityBaselineMigrationID:
		return identityBaselineMigrationHash, true
	case enrollmentMigrationID:
		return enrollmentMigrationHash, true
	case enrollmentOutboxMigrationID:
		return enrollmentOutboxMigrationHash, true
	default:
		return "", false
	}
}

func ensureCollection(ctx context.Context, database *mongo.Database, name string) error {
	if err := database.CreateCollection(ctx, name); err == nil {
		return nil
	}
	names, err := database.ListCollectionNames(ctx, bson.M{"name": name}, options.ListCollections().SetNameOnly(true))
	if err != nil || len(names) != 1 {
		return errors.New("MongoDB collection initialization failed")
	}
	return nil
}

func identityIndexes() []mongo.IndexModel {
	return []mongo.IndexModel{
		{Keys: bson.D{{Key: "credential_hash", Value: 1}}, Options: options.Index().SetName("credential_hash_1").SetUnique(true)},
		{Keys: bson.D{{Key: "credential_id", Value: 1}}, Options: options.Index().SetName("credential_id_1").SetUnique(true)},
		{Keys: bson.D{{Key: "enrollment_id", Value: 1}, {Key: "scope", Value: 1}}, Options: options.Index().SetName("enrollment_id_1_scope_1").SetUnique(true).SetPartialFilterExpression(bson.M{"enrollment_id": bson.M{"$type": "string"}})},
		{Keys: bson.D{{Key: "agent_id", Value: 1}, {Key: "scope", Value: 1}}, Options: options.Index().SetName("agent_id_1_scope_active_1").SetUnique(true).SetPartialFilterExpression(bson.M{"status": "ACTIVE"})},
		{Keys: bson.D{{Key: "node_id", Value: 1}}, Options: options.Index().SetName("node_id_active_1").SetUnique(true).SetPartialFilterExpression(bson.M{"node_id": bson.M{"$type": "string"}, "status": "ACTIVE"})},
		{Keys: bson.D{{Key: "instance_uid", Value: 1}}, Options: options.Index().SetName("instance_uid_active_1").SetUnique(true).SetPartialFilterExpression(bson.M{"instance_uid": bson.M{"$type": "string"}, "status": "ACTIVE"})},
	}
}
