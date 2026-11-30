package mongodb

import (
	"context"
	"errors"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// GetStatus returns the invitation and exchange state without disclosing secrets.
func (s *MongoEnrollmentStore) GetStatus(ctx context.Context, operationID string) (domain.EnrollmentStatus, error) {
	var invitation invitationRecord
	err := s.database.Collection(invitationsCollectionName).FindOne(ctx, bson.M{"operation_id": operationID}).Decode(&invitation)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return domain.EnrollmentStatus{}, domain.ErrEnrollmentNotFound
	}
	if err != nil {
		return domain.EnrollmentStatus{}, errEnrollmentStoreUnavailable
	}
	status := domain.EnrollmentStatus{
		OperationID: operationID, InvitationID: invitation.InvitationID, NodeID: invitation.NodeID, Status: invitation.Status,
	}
	if invitation.Status == string(domain.InvitationPending) && !invitation.ExpiresAt.After(s.clock()) {
		status.Status = string(domain.InvitationExpired)
	}
	if invitation.Status == string(domain.InvitationRedeemed) {
		status.Status = "EXCHANGED"
		status.AgentID = invitation.AgentID
		status.CredentialID = invitation.CredentialID
	}
	return status, nil
}

// GetInstallationByAgentID returns the active OpAMP identity, or a stable
// representative of revoked history. ObjectID ordering is not a lifecycle clock.
func (s *MongoEnrollmentStore) GetInstallationByAgentID(ctx context.Context, agentID string) (domain.EnrollmentInstallation, error) {
	filter := bson.M{"agent_id": agentID, "$or": opampScopeFilter(), "status": bson.M{"$in": bson.A{"ACTIVE", "REVOKED"}}}
	cursor, err := s.database.Collection(collectionName).Find(ctx, filter,
		options.Find().SetSort(bson.D{{Key: "status", Value: 1}, {Key: "_id", Value: -1}}).SetLimit(2))
	if err != nil {
		return domain.EnrollmentInstallation{}, errEnrollmentStoreUnavailable
	}
	var matches []record
	allErr := cursor.All(ctx, &matches)
	closeErr := cursor.Close(ctx)
	if allErr != nil || closeErr != nil {
		return domain.EnrollmentInstallation{}, errEnrollmentStoreUnavailable
	}
	if len(matches) == 0 {
		return domain.EnrollmentInstallation{}, domain.ErrEnrollmentNotFound
	}
	found := matches[0]
	if len(matches) > 1 && found.Status == "ACTIVE" && matches[1].Status == "ACTIVE" {
		return domain.EnrollmentInstallation{}, domain.ErrEnrollmentConflict
	}
	return domain.EnrollmentInstallation{
		InstallationID: found.AgentID, NodeID: found.NodeID, Status: found.Status, CredentialID: found.CredentialID,
	}, nil
}

// GetActiveInstallationByNode returns the sole active installation for a Node.
func (s *MongoEnrollmentStore) GetActiveInstallationByNode(ctx context.Context, nodeID string) (domain.EnrollmentInstallation, error) {
	cursor, err := s.database.Collection(collectionName).Find(ctx, bson.M{"node_id": nodeID, "status": "ACTIVE", "$or": opampScopeFilter()}, options.Find().SetLimit(2))
	if err != nil {
		return domain.EnrollmentInstallation{}, errEnrollmentStoreUnavailable
	}
	var matches []record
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
		return domain.EnrollmentInstallation{
			InstallationID: found.AgentID, NodeID: found.NodeID, Status: found.Status, CredentialID: found.CredentialID,
		}, nil
	default:
		return domain.EnrollmentInstallation{}, domain.ErrEnrollmentConflict
	}
}
