package mongodb

import (
	"context"
	"errors"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const enrollmentOutboxName = "identity_enrollment_outbox"

type enrollmentOutboxRecord struct {
	ID    string                     `bson:"_id"`
	Event domain.EnrollmentCompleted `bson:"event"`
}

// appendEnrollmentCompleted is called only inside the successful exchange transaction.
func (s *MongoEnrollmentStore) appendEnrollmentCompleted(ctx context.Context, invite invitationRecord, agentID, enrollmentID string) error {
	now := s.clock()
	event := domain.EnrollmentCompleted{
		EventID: "enrollment:" + invite.InvitationID, EventType: "fleet.enrollment.completed", SchemaVersion: 2, OccurredAt: now,
		Data: domain.EnrollmentCompletedData{OperationID: invite.InvitationID, InvitationID: invite.InvitationID, InstallationID: agentID, NodeID: invite.NodeID, FleetBindingID: enrollmentID},
	}
	_, err := s.database.Collection(enrollmentOutboxName).InsertOne(ctx, bson.M{"_id": event.EventID, "event": event, "available_at": now})
	return err
}

// MongoEnrollmentOutbox provides a leased, at-least-once delivery queue.
type MongoEnrollmentOutbox struct {
	collection   *mongo.Collection
	databaseName string
}

var _ port.EnrollmentOutbox = (*MongoEnrollmentOutbox)(nil)

// NewMongoEnrollmentOutbox uses the same database as enrollment transactions.
func NewMongoEnrollmentOutbox(database *mongo.Database) *MongoEnrollmentOutbox {
	return &MongoEnrollmentOutbox{collection: database.Collection(enrollmentOutboxName), databaseName: database.Name()}
}

// Claim atomically leases one due event. A crashed worker's lease expires.
func (s *MongoEnrollmentOutbox) Claim(ctx context.Context, now time.Time, lease time.Duration, owner string) (*domain.EnrollmentCompleted, error) {
	var record enrollmentOutboxRecord
	err := s.collection.FindOneAndUpdate(ctx,
		bson.M{"delivered_at": bson.M{"$exists": false}, "available_at": bson.M{"$lte": now}},
		bson.M{"$set": bson.M{"owner": owner, "available_at": now.Add(lease)}},
		options.FindOneAndUpdate().SetSort(bson.D{{Key: "available_at", Value: 1}, {Key: "_id", Value: 1}}).SetReturnDocument(options.After)).Decode(&record)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, errEnrollmentStoreUnavailable
	}
	if err := durabilityOutboxFault(ctx, s.databaseName, record.Event.EventID, "after-claim"); err != nil {
		return nil, err
	}
	return &record.Event, nil
}

// MarkDelivered records durable acceptance, not Core business completion.
func (s *MongoEnrollmentOutbox) MarkDelivered(ctx context.Context, id, owner, invocationID string, now time.Time) error {
	if err := durabilityOutboxFault(ctx, s.databaseName, id, "before-ack"); err != nil {
		return err
	}
	result, err := s.collection.UpdateOne(ctx, bson.M{"_id": id, "owner": owner, "delivered_at": bson.M{"$exists": false}}, bson.M{"$set": bson.M{"delivered_at": now, "invocation_id": invocationID}, "$unset": bson.M{"owner": ""}})
	if err != nil || result.MatchedCount != 1 {
		return errEnrollmentStoreUnavailable
	}
	return nil
}

// Release postpones one failed delivery without blocking other events.
func (s *MongoEnrollmentOutbox) Release(ctx context.Context, id, owner string, next time.Time) error {
	result, err := s.collection.UpdateOne(ctx, bson.M{"_id": id, "owner": owner, "delivered_at": bson.M{"$exists": false}}, bson.M{"$set": bson.M{"available_at": next}, "$unset": bson.M{"owner": ""}})
	if err != nil || result.MatchedCount != 1 {
		return errEnrollmentStoreUnavailable
	}
	return nil
}
