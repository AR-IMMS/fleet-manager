package mongodb

import (
	"context"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// ListInstallations roots queries in identity_agents and composes each Agent's
// active or latest revoked enrollment and its OpAMP credential ID.
func (s *MongoEnrollmentStore) ListInstallations(ctx context.Context, q port.InstallationListQuery) (port.InstallationPage, error) {
	if q.Limit < 1 || q.Limit > 50 {
		return port.InstallationPage{}, domain.ErrEnrollmentConflict
	}
	enrollmentLookup := bson.D{
		{Key: "from", Value: enrollmentsCollectionName},
		{Key: "let", Value: bson.M{"aid": "$_id"}},
		{Key: "pipeline", Value: mongo.Pipeline{
			{{Key: "$match", Value: bson.M{"$expr": bson.M{"$eq": bson.A{"$agent_id", "$$aid"}}}}},
			{{Key: "$sort", Value: bson.D{{Key: "status", Value: 1}, {Key: "enrolled_at", Value: -1}, {Key: "_id", Value: -1}}}},
			{{Key: "$project", Value: bson.M{"_id": 1, "node_id": 1, "status": 1}}},
		}},
		{Key: "as", Value: "enrollments"},
	}
	credentialLookup := bson.D{
		{Key: "from", Value: credentialsCollectionName},
		{Key: "let", Value: bson.M{"eid": "$selected._id", "aid": "$_id"}},
		{Key: "pipeline", Value: mongo.Pipeline{
			{{Key: "$match", Value: bson.M{"$expr": bson.M{"$and": bson.A{
				bson.M{"$eq": bson.A{"$enrollment_id", "$$eid"}},
				bson.M{"$eq": bson.A{"$agent_id", "$$aid"}},
				bson.M{"$eq": bson.A{"$scope", string(domain.ScopeOpAMPConnect)}},
			}}}}},
			{{Key: "$limit", Value: int64(1)}},
			{{Key: "$project", Value: bson.M{"_id": 1}}},
		}},
		{Key: "as", Value: "credentials"},
	}

	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: bson.M{"_id": bson.M{"$gt": q.After}}}},
		{{Key: "$sort", Value: bson.D{{Key: "_id", Value: 1}}}},
		{{Key: "$lookup", Value: enrollmentLookup}},
		{{Key: "$addFields", Value: bson.M{
			"selected": bson.M{"$arrayElemAt": bson.A{"$enrollments", 0}},
			"active_count": bson.M{"$size": bson.M{"$filter": bson.M{
				"input": "$enrollments",
				"as":    "e",
				"cond":  bson.M{"$eq": bson.A{"$$e.status", string(domain.EnrollmentActive)}},
			}}},
		}}},
		{{Key: "$lookup", Value: credentialLookup}},
		{{Key: "$project", Value: bson.M{
			"_id":             1,
			"installation_id": "$_id",
			"node_id":         bson.M{"$ifNull": bson.A{"$selected.node_id", ""}},
			"status":          bson.M{"$ifNull": bson.A{"$selected.status", "UNKNOWN"}},
			"credential_id":   bson.M{"$ifNull": bson.A{bson.M{"$arrayElemAt": bson.A{"$credentials._id", 0}}, ""}},
			"active_count":    1,
		}}},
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

	cursor, err := s.database.Collection(agentsCollectionName).Aggregate(ctx, pipeline)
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
		result.Items = append(result.Items, domain.EnrollmentInstallation{
			InstallationID: row.InstallationID,
			NodeID:         row.NodeID,
			Status:         row.Status,
			CredentialID:   row.CredentialID,
		})
	}
	return result, nil
}
