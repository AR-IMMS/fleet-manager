package mongodb

import (
	"context"
	"errors"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

var _ port.EnrollmentEventStore = (*MongoEnrollmentStore)(nil)

// ListUnpublishedEnrollments returns enrollments missing event_published_at ordered by enrolled_at.
func (s *MongoEnrollmentStore) ListUnpublishedEnrollments(ctx context.Context, limit int) ([]domain.EnrollmentCompleted, error) {
	if ctx == nil || s == nil || s.database == nil {
		return nil, errEnrollmentStoreUnavailable
	}
	if limit <= 0 {
		limit = 100
	}
	cursor, err := s.database.Collection(enrollmentsCollectionName).Find(
		ctx,
		bson.M{"event_published_at": bson.M{"$exists": false}},
		options.Find().
			SetSort(bson.D{{Key: "enrolled_at", Value: 1}, {Key: "_id", Value: 1}}).
			SetLimit(int64(limit)),
	)
	if err != nil {
		return nil, errEnrollmentStoreUnavailable
	}
	defer func() { _ = cursor.Close(ctx) }()

	var records []enrollmentRecord
	if err := cursor.All(ctx, &records); err != nil {
		return nil, errEnrollmentStoreUnavailable
	}

	out := make([]domain.EnrollmentCompleted, 0, len(records))
	for _, rec := range records {
		out = append(out, domain.EnrollmentCompleted{
			EventID:       "enrollment:" + rec.InvitationID,
			EventType:     "fleet.enrollment.completed",
			SchemaVersion: 2,
			OccurredAt:    rec.EnrolledAt,
			Data: domain.EnrollmentCompletedData{
				OperationID:    rec.InvitationID,
				InvitationID:   rec.InvitationID,
				InstallationID: rec.AgentID,
				NodeID:         rec.NodeID,
				FleetBindingID: rec.ID,
			},
		})
	}
	return out, nil
}

// MarkEnrollmentEventPublished idempotently stamps event_published_at on an enrollment.
func (s *MongoEnrollmentStore) MarkEnrollmentEventPublished(ctx context.Context, enrollmentID string, publishedAt time.Time) error {
	if ctx == nil || s == nil || s.database == nil {
		return errEnrollmentStoreUnavailable
	}
	if enrollmentID == "" {
		return errors.New("enrollment ID is required")
	}
	if _, err := s.database.Collection(enrollmentsCollectionName).UpdateOne(
		ctx,
		bson.M{"_id": enrollmentID, "event_published_at": bson.M{"$exists": false}},
		bson.M{"$set": bson.M{"event_published_at": publishedAt.UTC()}},
	); err != nil {
		return errEnrollmentStoreUnavailable
	}
	return nil
}
