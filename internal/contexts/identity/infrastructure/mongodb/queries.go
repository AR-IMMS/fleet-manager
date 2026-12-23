package mongodb

import (
	"context"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// GetInstallationByAgentID roots lookup in identity_agents and composes the
// active or latest revoked enrollment, connectivity, config state, host metadata, and management authority.
func (s *MongoEnrollmentStore) GetInstallationByAgentID(ctx context.Context, agentIDRaw string) (domain.EnrollmentInstallation, error) {
	agentID, err := domain.ParseAgentID(agentIDRaw)
	if err != nil {
		return domain.EnrollmentInstallation{}, domain.ErrEnrollmentNotFound
	}
	onlineCutoff := s.clock().Add(-domain.OnlineConnectivityWindow)
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: bson.M{"_id": agentID.String()}}},
	}
	pipeline = append(pipeline, buildInstallationEnrichmentStages(onlineCutoff)...)

	cursor, err := s.database.Collection(agentsCollectionName).Aggregate(ctx, pipeline)
	if err != nil {
		return domain.EnrollmentInstallation{}, errEnrollmentStoreUnavailable
	}
	defer func() { _ = cursor.Close(ctx) }()
	var rows []installationProjectionRow
	if err = cursor.All(ctx, &rows); err != nil {
		return domain.EnrollmentInstallation{}, errEnrollmentStoreUnavailable
	}
	if len(rows) == 0 {
		return domain.EnrollmentInstallation{}, domain.ErrEnrollmentNotFound
	}
	if rows[0].ActiveCount > 1 {
		return domain.EnrollmentInstallation{}, domain.ErrEnrollmentConflict
	}
	return rowToEnrollmentInstallation(rows[0]), nil
}

// GetActiveInstallationByNode returns the sole active Agent enrollment for a Node.
func (s *MongoEnrollmentStore) GetActiveInstallationByNode(ctx context.Context, nodeID string) (domain.EnrollmentInstallation, error) {
	cursor, err := s.database.Collection(enrollmentsCollectionName).Find(
		ctx,
		bson.M{"node_id": nodeID, "status": string(domain.EnrollmentActive)},
		options.Find().SetLimit(2),
	)
	if err != nil {
		return domain.EnrollmentInstallation{}, errEnrollmentStoreUnavailable
	}
	var matches []enrollmentRecord
	allErr := cursor.All(ctx, &matches)
	closeErr := cursor.Close(ctx)
	if allErr != nil || closeErr != nil {
		return domain.EnrollmentInstallation{}, errEnrollmentStoreUnavailable
	}
	switch len(matches) {
	case 0:
		return domain.EnrollmentInstallation{}, domain.ErrEnrollmentNotFound
	case 1:
		found := matches[0]
		exists, err := s.agents.exists(ctx, found.AgentID)
		if err != nil {
			return domain.EnrollmentInstallation{}, errEnrollmentStoreUnavailable
		}
		if !exists {
			return domain.EnrollmentInstallation{}, domain.ErrEnrollmentConflict
		}
		return domain.EnrollmentInstallation{
			InstallationID: found.AgentID,
			NodeID:         found.NodeID,
			Status:         found.Status,
			EnrollmentID:   found.ID,
		}, nil
	default:
		return domain.EnrollmentInstallation{}, domain.ErrEnrollmentConflict
	}
}
