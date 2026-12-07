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
func (s *MongoEnrollmentStore) GetStatus(ctx context.Context, operationID string) (domain.EnrollmentStatusSummary, error) {
	var invitation invitationRecord
	err := s.database.Collection(invitationsCollectionName).FindOne(ctx, bson.M{"operation_id": operationID}).Decode(&invitation)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return domain.EnrollmentStatusSummary{}, domain.ErrEnrollmentNotFound
	}
	if err != nil {
		return domain.EnrollmentStatusSummary{}, errEnrollmentStoreUnavailable
	}
	status := domain.EnrollmentStatusSummary{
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

// GetInstallationByAgentID roots lookup in identity_agents and composes the
// active or latest revoked enrollment and its OpAMP credential ID.
func (s *MongoEnrollmentStore) GetInstallationByAgentID(ctx context.Context, agentIDRaw string) (domain.EnrollmentInstallation, error) {
	agentID, err := domain.ParseAgentID(agentIDRaw)
	if err != nil {
		return domain.EnrollmentInstallation{}, domain.ErrEnrollmentNotFound
	}
	exists, err := s.agents.exists(ctx, agentID.String())
	if err != nil {
		return domain.EnrollmentInstallation{}, errEnrollmentStoreUnavailable
	}
	if !exists {
		return domain.EnrollmentInstallation{}, domain.ErrEnrollmentNotFound
	}

	cursor, err := s.database.Collection(enrollmentsCollectionName).Find(
		ctx,
		bson.M{"agent_id": agentID.String(), "status": bson.M{"$in": bson.A{string(domain.EnrollmentActive), string(domain.EnrollmentRevoked)}}},
		options.Find().SetSort(bson.D{{Key: "status", Value: 1}, {Key: "enrolled_at", Value: -1}, {Key: "_id", Value: -1}}).SetLimit(2),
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
	if len(matches) == 0 {
		return domain.EnrollmentInstallation{
			InstallationID: agentID.String(),
			Status:         "UNKNOWN",
		}, nil
	}
	selected := matches[0]
	if len(matches) > 1 && selected.Status == string(domain.EnrollmentActive) && matches[1].Status == string(domain.EnrollmentActive) {
		return domain.EnrollmentInstallation{}, domain.ErrEnrollmentConflict
	}
	credID, err := s.findEnrollmentOpAMPCredentialID(ctx, selected.ID, agentID.String())
	if err != nil {
		return domain.EnrollmentInstallation{}, err
	}
	return domain.EnrollmentInstallation{
		InstallationID: agentID.String(),
		NodeID:         selected.NodeID,
		Status:         selected.Status,
		CredentialID:   credID,
	}, nil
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
		credID, err := s.findEnrollmentOpAMPCredentialID(ctx, found.ID, found.AgentID)
		if err != nil {
			return domain.EnrollmentInstallation{}, err
		}
		return domain.EnrollmentInstallation{
			InstallationID: found.AgentID,
			NodeID:         found.NodeID,
			Status:         found.Status,
			CredentialID:   credID,
		}, nil
	default:
		return domain.EnrollmentInstallation{}, domain.ErrEnrollmentConflict
	}
}

func (s *MongoEnrollmentStore) findEnrollmentOpAMPCredentialID(ctx context.Context, enrollmentID, agentID string) (string, error) {
	var opamp credentialRecord
	err := s.credentials.collection.FindOne(ctx, bson.M{
		"enrollment_id": enrollmentID,
		"agent_id":      agentID,
		"scope":         string(domain.ScopeOpAMPConnect),
	}).Decode(&opamp)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return "", nil
	}
	if err != nil {
		return "", errEnrollmentStoreUnavailable
	}
	return opamp.ID, nil
}
