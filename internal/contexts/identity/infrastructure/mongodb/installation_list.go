package mongodb

import (
	"context"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// ListInstallations uses the same representative rule as GetInstallationByAgentID.
// Filters apply after grouping, so a revoked historical credential cannot mask an active installation.
func (s *MongoEnrollmentStore) ListInstallations(ctx context.Context, q port.InstallationListQuery) (port.InstallationPage, error) {
	if q.Limit < 1 || q.Limit > 50 {
		return port.InstallationPage{}, domain.ErrEnrollmentConflict
	}
	filter := bson.M{"agent_id": bson.M{"$gt": q.After}, "$or": opampScopeFilter(), "status": bson.M{"$in": bson.A{"ACTIVE", "REVOKED"}}}
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: filter}},
		{{Key: "$sort", Value: bson.D{{Key: "agent_id", Value: 1}, {Key: "status", Value: 1}, {Key: "_id", Value: -1}}}},
		{{Key: "$group", Value: bson.M{"_id": "$agent_id", "installation_id": bson.M{"$first": "$agent_id"}, "node_id": bson.M{"$first": "$node_id"}, "status": bson.M{"$first": "$status"}, "credential_id": bson.M{"$first": "$credential_id"}, "active_count": bson.M{"$sum": bson.M{"$cond": bson.A{bson.M{"$eq": bson.A{"$status", "ACTIVE"}}, 1, 0}}}}}},
	}
	post := bson.M{}
	if q.NodeID != "" {
		post["node_id"] = q.NodeID
	}
	if q.Status != "" {
		post["status"] = q.Status
	}
	if len(post) > 0 {
		pipeline = append(pipeline, bson.D{{Key: "$match", Value: post}})
	}
	pipeline = append(pipeline, bson.D{{Key: "$sort", Value: bson.D{{Key: "_id", Value: 1}}}}, bson.D{{Key: "$limit", Value: int64(q.Limit + 1)}})
	cursor, err := s.database.Collection(collectionName).Aggregate(ctx, pipeline)
	if err != nil {
		return port.InstallationPage{}, errEnrollmentStoreUnavailable
	}
	defer func() { _ = cursor.Close(ctx) }()
	var rows []struct {
		InstallationID string `bson:"installation_id"`
		NodeID         string `bson:"node_id"`
		Status         string `bson:"status"`
		CredentialID   string `bson:"credential_id"`
		ActiveCount    int    `bson:"active_count"`
	}
	if err = cursor.All(ctx, &rows); err != nil {
		return port.InstallationPage{}, errEnrollmentStoreUnavailable
	}
	result := port.InstallationPage{Items: make([]domain.EnrollmentInstallation, 0, q.Limit)}
	for i, row := range rows {
		if row.ActiveCount > 1 {
			return port.InstallationPage{}, domain.ErrEnrollmentConflict
		}
		if i == q.Limit {
			result.NextCursor = result.Items[i-1].InstallationID
			break
		}
		result.Items = append(result.Items, domain.EnrollmentInstallation{InstallationID: row.InstallationID, NodeID: row.NodeID, Status: row.Status, CredentialID: row.CredentialID})
	}
	return result, nil
}
