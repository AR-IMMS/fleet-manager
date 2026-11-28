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

// GetInstallationByAgentID returns only identifiers and active/revoked state.
func (s *MongoEnrollmentStore) GetInstallationByAgentID(ctx context.Context, agentID string) (domain.EnrollmentInstallation, error) {
	var found record
	err := s.database.Collection(collectionName).FindOne(ctx, bson.M{"agent_id": agentID}).Decode(&found)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return domain.EnrollmentInstallation{}, domain.ErrEnrollmentNotFound
	}
	if err != nil {
		return domain.EnrollmentInstallation{}, errEnrollmentStoreUnavailable
	}
	if found.Status != "ACTIVE" && found.Status != "REVOKED" {
		return domain.EnrollmentInstallation{}, errEnrollmentStoreUnavailable
	}
	return domain.EnrollmentInstallation{
		InstallationID: found.AgentID, NodeID: found.NodeID, Status: found.Status,
	}, nil
}

// GetActiveInstallationByNode returns the sole active installation for a Node.
func (s *MongoEnrollmentStore) GetActiveInstallationByNode(ctx context.Context, nodeID string) (domain.EnrollmentInstallation, error) {
	cursor, err := s.database.Collection(collectionName).Find(ctx, bson.M{"node_id": nodeID, "status": "ACTIVE"}, options.Find().SetLimit(2))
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
			InstallationID: found.AgentID, NodeID: found.NodeID, Status: found.Status,
		}, nil
	default:
		return domain.EnrollmentInstallation{}, domain.ErrEnrollmentConflict
	}
}
