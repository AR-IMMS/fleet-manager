package mongodb

import (
	"context"
	"fmt"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// EnsureEnrollmentIndexes installs indexes used by enrollment idempotency and
// uniqueness. It is separate from versioned migration history.
func EnsureEnrollmentIndexes(ctx context.Context, database *mongo.Database) error {
	if database == nil {
		return fmt.Errorf("enrollment index database is required")
	}
	if err := dropNamedIndex(ctx, database.Collection(attemptsCollectionName), "agent_id_1"); err != nil {
		return fmt.Errorf("remove legacy enrollment Agent uniqueness index: %w", err)
	}
	_, err := database.Collection(invitationsCollectionName).Indexes().CreateMany(ctx, []mongo.IndexModel{
		{Keys: bson.D{{Key: "operation_id", Value: 1}}, Options: options.Index().SetName("operation_id_1").SetUnique(true)},
		{Keys: bson.D{{Key: "core_principal_id", Value: 1}, {Key: "idempotency_hash", Value: 1}}, Options: options.Index().SetName("core_principal_id_1_idempotency_hash_1").SetUnique(true).SetPartialFilterExpression(bson.M{"core_principal_id": bson.M{"$type": "string"}})},
		{Keys: bson.D{{Key: "invitation_id", Value: 1}}, Options: options.Index().SetName("invitation_id_1").SetUnique(true)},
		{Keys: bson.D{{Key: "token_hash", Value: 1}}, Options: options.Index().SetName("token_hash_1").SetUnique(true)},
	})
	if err != nil {
		return fmt.Errorf("reconcile enrollment invitation indexes: %w", err)
	}
	_, err = database.Collection(attemptsCollectionName).Indexes().CreateMany(ctx, []mongo.IndexModel{
		{Keys: bson.D{{Key: "attempt_id", Value: 1}}, Options: options.Index().SetName("attempt_id_1").SetUnique(true)},
		{Keys: bson.D{{Key: "agent_id", Value: 1}}, Options: options.Index().SetName("agent_id_history_1")},
		{Keys: bson.D{{Key: "expires_at", Value: 1}}, Options: options.Index().SetName("expires_at_1").SetExpireAfterSeconds(0)},
	})
	if err != nil {
		return fmt.Errorf("reconcile enrollment attempt indexes: %w", err)
	}
	_, err = database.Collection(invitationEscrowName).Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys: bson.D{{Key: "expires_at", Value: 1}}, Options: options.Index().SetName("expires_at_1").SetExpireAfterSeconds(0),
	})
	if err != nil {
		return fmt.Errorf("reconcile invitation escrow indexes: %w", err)
	}
	_, err = database.Collection(gateOperationsName).Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "node_id", Value: 1}, {Key: "operation_id", Value: 1}},
		Options: options.Index().SetName("node_id_1_operation_id_1"),
	})
	if err != nil {
		return fmt.Errorf("reconcile enrollment gate operation indexes: %w", err)
	}
	if err := dropLegacyActorIdempotencyIndex(ctx, database.Collection(invitationsCollectionName)); err != nil {
		return fmt.Errorf("remove legacy actor-scoped invitation idempotency index: %w", err)
	}
	_, err = database.Collection(enrollmentOutboxName).Indexes().CreateOne(ctx, mongo.IndexModel{Keys: bson.D{{Key: "available_at", Value: 1}, {Key: "_id", Value: 1}}, Options: options.Index().SetName("pending_delivery_1")})
	return err
}

func dropLegacyActorIdempotencyIndex(ctx context.Context, collection *mongo.Collection) error {
	indexes := collection.Indexes()
	exists, err := hasIndex(ctx, indexes, "actor_id_1_idempotency_hash_1")
	if err != nil || !exists {
		return err
	}
	if err := indexes.DropOne(ctx, "actor_id_1_idempotency_hash_1"); err != nil {
		stillExists, inspectErr := hasIndex(ctx, indexes, "actor_id_1_idempotency_hash_1")
		if inspectErr == nil && !stillExists {
			return nil
		}
		return err
	}
	return nil
}

func hasIndex(ctx context.Context, indexes mongo.IndexView, name string) (bool, error) {
	cursor, err := indexes.List(ctx)
	if err != nil {
		return false, err
	}
	var specifications []struct {
		Name string `bson:"name"`
	}
	if err := cursor.All(ctx, &specifications); err != nil {
		return false, err
	}
	if err := cursor.Close(ctx); err != nil {
		return false, err
	}
	for _, specification := range specifications {
		if specification.Name == name {
			return true, nil
		}
	}
	return false, nil
}
