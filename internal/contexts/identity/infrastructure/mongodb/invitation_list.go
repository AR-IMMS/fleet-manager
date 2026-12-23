package mongodb

import (
	"context"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// ListInvitations returns bounded secret-free invitation metadata sorted by _id.
func (s *MongoEnrollmentStore) ListInvitations(ctx context.Context, q port.InvitationListQuery) (port.InvitationPage, error) {
	if q.Limit < 1 || q.Limit > 50 {
		return port.InvitationPage{}, domain.ErrEnrollmentConflict
	}
	now := s.clock()
	filter := buildListInvitationsFilter(q, now)
	opts := options.Find().
		SetSort(bson.D{{Key: "_id", Value: 1}}).
		SetLimit(int64(q.Limit + 1)).
		SetProjection(bson.M{
			"_id":             1,
			"invitation_id":   1,
			"node_id":         1,
			"status":          1,
			"expires_at":      1,
			"target_agent_id": 1,
			"agent_id":        1,
			"enrollment_id":   1,
			"actor_id":        1,
			"created_at":      1,
		})

	cursor, err := s.database.Collection(invitationsCollectionName).Find(ctx, filter, opts)
	if err != nil {
		return port.InvitationPage{}, errEnrollmentStoreUnavailable
	}
	defer func() { _ = cursor.Close(ctx) }()

	var rows []invitationRecord
	if err = cursor.All(ctx, &rows); err != nil {
		return port.InvitationPage{}, errEnrollmentStoreUnavailable
	}

	result := port.InvitationPage{Items: make([]domain.EnrollmentInvitationSummary, 0, q.Limit)}
	for i, row := range rows {
		if i == q.Limit {
			result.NextCursor = result.Items[i-1].InvitationID
			break
		}
		effectiveStatus := domain.EnrollmentInvitationStatus(row.Status)
		if effectiveStatus == domain.InvitationPending && !row.ExpiresAt.After(now) {
			effectiveStatus = domain.InvitationExpired
		}
		invID := row.InvitationID
		if invID == "" {
			invID = row.ID
		}
		result.Items = append(result.Items, domain.EnrollmentInvitationSummary{
			InvitationID:  invID,
			NodeID:        row.NodeID,
			Status:        effectiveStatus,
			ExpiresAt:     row.ExpiresAt,
			TargetAgentID: row.TargetAgentID,
			AgentID:       row.AgentID,
			EnrollmentID:  row.EnrollmentID,
			CreatedBy:     row.ActorID,
			CreatedAt:     row.CreatedAt,
		})
	}
	return result, nil
}

func buildListInvitationsFilter(q port.InvitationListQuery, now time.Time) bson.M {
	clauses := make(bson.A, 0, 4)
	if q.After != "" {
		clauses = append(clauses, bson.M{"_id": bson.M{"$gt": q.After}})
	}
	if q.NodeID != "" {
		clauses = append(clauses, bson.M{"node_id": q.NodeID})
	}
	if q.TargetAgentID != "" {
		clauses = append(clauses, bson.M{"target_agent_id": q.TargetAgentID})
	}
	switch q.Status {
	case string(domain.InvitationPending):
		clauses = append(clauses, bson.M{
			"status":     string(domain.InvitationPending),
			"expires_at": bson.M{"$gt": now},
		})
	case string(domain.InvitationExpired):
		clauses = append(clauses, bson.M{
			"$or": bson.A{
				bson.M{"status": string(domain.InvitationExpired)},
				bson.M{
					"status":     string(domain.InvitationPending),
					"expires_at": bson.M{"$lte": now},
				},
			},
		})
	case string(domain.InvitationRedeemed), string(domain.InvitationCancelled):
		clauses = append(clauses, bson.M{"status": q.Status})
	}
	switch len(clauses) {
	case 0:
		return bson.M{}
	case 1:
		return clauses[0].(bson.M)
	default:
		return bson.M{"$and": clauses}
	}
}
