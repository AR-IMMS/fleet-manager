//go:build integration

package mongodb

import (
	"context"
	"os"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func TestEnsureValidatedCollectionAutoMigratesAndRespectsOptOut(t *testing.T) {
	uri := os.Getenv("FLEET_MONGODB_URI")
	if uri == "" {
		t.Skip("FLEET_MONGODB_URI not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	client, err := mongo.Connect(options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatalf("connect mongodb: %v", err)
	}
	defer func() { _ = client.Disconnect(context.Background()) }()

	dbName := "test_schema_migrate_" + time.Now().UTC().Format("20060102150405")
	db := client.Database(dbName)
	defer func() { _ = db.Drop(context.Background()) }()

	v1 := bson.M{
		"$jsonSchema": bson.M{
			"bsonType":             "object",
			"required":             bson.A{"_id", "name"},
			"additionalProperties": false,
			"properties": bson.M{
				"_id":  bson.M{"bsonType": "string"},
				"name": bson.M{"bsonType": "string"},
			},
		},
	}
	v2 := bson.M{
		"$jsonSchema": bson.M{
			"bsonType":             "object",
			"required":             bson.A{"_id", "name"},
			"additionalProperties": false,
			"properties": bson.M{
				"_id":   bson.M{"bsonType": "string"},
				"name":  bson.M{"bsonType": "string"},
				"label": bson.M{"bsonType": "string"},
			},
		},
	}

	const colName = "sample_items"
	if err := EnsureValidatedCollection(ctx, db, colName, v1, true); err != nil {
		t.Fatalf("initial EnsureValidatedCollection() failed: %v", err)
	}
	if _, err := db.Collection(colName).InsertOne(ctx, bson.M{"_id": "item-1", "name": "alpha"}); err != nil {
		t.Fatalf("seed sample item: %v", err)
	}

	// With autoMigrate=false, mismatch must fail closed.
	if err := EnsureValidatedCollection(ctx, db, colName, v2, false); err == nil {
		t.Fatal("expected conflict error when autoMigrate=false")
	}

	// With autoMigrate=true, collMod reconciles validator and preserves existing documents.
	if err := EnsureValidatedCollection(ctx, db, colName, v2, true); err != nil {
		t.Fatalf("autoMigrate EnsureValidatedCollection() failed: %v", err)
	}
	if _, err := db.Collection(colName).InsertOne(ctx, bson.M{"_id": "item-2", "name": "beta", "label": "v2"}); err != nil {
		t.Fatalf("insert doc with migrated field failed: %v", err)
	}
	count, err := db.Collection(colName).CountDocuments(ctx, bson.M{})
	if err != nil || count != 2 {
		t.Fatalf("expected 2 documents after migration, got count=%d err=%v", count, err)
	}
	migCount, err := db.Collection(schemaMigrationsCollectionName).CountDocuments(ctx, bson.M{"_id": colName})
	if err != nil || migCount != 1 {
		t.Fatalf("expected migration audit record, got count=%d err=%v", migCount, err)
	}
}
