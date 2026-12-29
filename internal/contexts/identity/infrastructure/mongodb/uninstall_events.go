package mongodb

import (
	"context"
	"errors"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

var _ port.UninstallEventStore = (*MongoEnrollmentStore)(nil)

// ListUnpublishedUninstalls returns durable self-uninstall outbox entries missing
// published_at ordered by occurred_at ascending.
func (s *MongoEnrollmentStore) ListUnpublishedUninstalls(ctx context.Context, limit int) ([]port.UninstallEventRecord, error) {
	if ctx == nil || s == nil || s.database == nil {
		return nil, errEnrollmentStoreUnavailable
	}
	if limit <= 0 {
		limit = 100
	}
	cursor, err := s.database.Collection(uninstallOutboxCollectionName).Find(
		ctx,
		bson.M{"published_at": bson.M{"$exists": false}},
		options.Find().
			SetSort(bson.D{{Key: "occurred_at", Value: 1}, {Key: "_id", Value: 1}}).
			SetLimit(int64(limit)),
	)
	if err != nil {
		return nil, errEnrollmentStoreUnavailable
	}
	defer func() { _ = cursor.Close(ctx) }()

	var records []uninstallOutboxRecord
	if err := cursor.All(ctx, &records); err != nil {
		return nil, errEnrollmentStoreUnavailable
	}

	out := make([]port.UninstallEventRecord, 0, len(records))
	for _, rec := range records {
		out = append(out, port.UninstallEventRecord{
			EnrollmentID: rec.ID,
			AgentID:      rec.AgentID,
			NodeID:       rec.NodeID,
			Reason:       rec.Reason,
			AgentVersion: rec.AgentVersion,
			Purge:        rec.Purge,
			OccurredAt:   rec.OccurredAt.UTC(),
		})
	}
	return out, nil
}

// MarkUninstallEventPublished idempotently stamps published_at on an uninstall outbox row.
func (s *MongoEnrollmentStore) MarkUninstallEventPublished(ctx context.Context, enrollmentID string, publishedAt time.Time) error {
	if ctx == nil || s == nil || s.database == nil {
		return errEnrollmentStoreUnavailable
	}
	if enrollmentID == "" {
		return errors.New("enrollment ID is required")
	}
	if _, err := s.database.Collection(uninstallOutboxCollectionName).UpdateOne(
		ctx,
		bson.M{"_id": enrollmentID, "published_at": bson.M{"$exists": false}},
		bson.M{"$set": bson.M{"published_at": publishedAt.UTC()}},
	); err != nil {
		return errEnrollmentStoreUnavailable
	}
	return nil
}
