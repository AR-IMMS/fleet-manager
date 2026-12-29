package mongodb

import (
	"context"
	"errors"
	"strings"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readconcern"
)

// RevokeAgent idempotently revokes an enrolled Agent's enrollment + both scoped
// credentials and/or cancels any pending invitations for the target Node within
// one snapshot-isolated MongoDB transaction.
//
// When both AgentID and EnrollmentID are empty, NodeID is required and all
// PENDING invitations for that Node are cancelled without error.
func (s *MongoEnrollmentStore) RevokeAgent(ctx context.Context, cmd port.RevokeAgentCommand) error {
	if ctx == nil || s.client == nil {
		return errEnrollmentStoreUnavailable
	}
	if (cmd.AgentID == "") != (cmd.EnrollmentID == "") {
		return domain.ErrEnrollmentConflict
	}
	if cmd.AgentID == "" {
		if cmd.NodeID == "" || strings.TrimSpace(cmd.NodeID) != cmd.NodeID {
			return domain.ErrEnrollmentConflict
		}
	} else {
		if _, err := domain.ParseAgentID(cmd.AgentID); err != nil {
			return domain.ErrEnrollmentConflict
		}
		if !domain.IsValidUUIDv4(cmd.EnrollmentID) {
			return domain.ErrEnrollmentConflict
		}
		if cmd.NodeID != "" && strings.TrimSpace(cmd.NodeID) != cmd.NodeID {
			return domain.ErrEnrollmentConflict
		}
	}

	session, err := s.client.StartSession()
	if err != nil {
		return errEnrollmentStoreUnavailable
	}
	defer session.EndSession(ctx)

	_, err = session.WithTransaction(ctx, func(txCtx context.Context) (any, error) {
		return nil, s.revokeAgentInTransaction(txCtx, cmd)
	}, options.Transaction().SetReadConcern(readconcern.Snapshot()))
	if err != nil {
		if errors.Is(err, domain.ErrEnrollmentNotFound) || errors.Is(err, domain.ErrEnrollmentConflict) {
			return err
		}
		return errEnrollmentStoreUnavailable
	}
	return nil
}

func (s *MongoEnrollmentStore) revokeAgentInTransaction(ctx context.Context, cmd port.RevokeAgentCommand) error {
	if cmd.AgentID == "" && cmd.EnrollmentID == "" {
		return s.cancelPendingNodeInvitations(ctx, cmd.NodeID)
	}

	var enrollment enrollmentRecord
	err := s.database.Collection(enrollmentsCollectionName).FindOne(ctx, bson.M{"_id": cmd.EnrollmentID}).Decode(&enrollment)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return domain.ErrEnrollmentNotFound
	}
	if err != nil {
		return err
	}
	if enrollment.AgentID != cmd.AgentID || (cmd.NodeID != "" && enrollment.NodeID != cmd.NodeID) {
		return domain.ErrEnrollmentConflict
	}

	if err := s.credentials.revokeEnrollmentInTransaction(ctx, port.RevokeEnrollmentCommand{
		AgentID:           cmd.AgentID,
		NodeID:            enrollment.NodeID,
		ExpectedBindingID: cmd.EnrollmentID,
	}); err != nil {
		return err
	}

	nodeID := cmd.NodeID
	if nodeID == "" {
		nodeID = enrollment.NodeID
	}
	if cmd.UninstallOutbox != nil {
		if err := s.insertUninstallOutboxInTransaction(ctx, cmd.EnrollmentID, cmd.AgentID, nodeID, *cmd.UninstallOutbox); err != nil {
			return err
		}
	}
	if nodeID != "" {
		return s.cancelPendingNodeInvitations(ctx, nodeID)
	}
	return nil
}

func (s *MongoEnrollmentStore) insertUninstallOutboxInTransaction(
	ctx context.Context,
	enrollmentID, agentID, nodeID string,
	outbox port.UninstallOutboxInput,
) error {
	setOnInsert := bson.M{
		"_id":         enrollmentID,
		"agent_id":    agentID,
		"reason":      outbox.Reason,
		"purge":       outbox.Purge,
		"occurred_at": outbox.OccurredAt.UTC(),
	}
	if nodeID != "" {
		setOnInsert["node_id"] = nodeID
	}
	if outbox.AgentVersion != "" {
		setOnInsert["agent_version"] = outbox.AgentVersion
	}
	_, err := s.database.Collection(uninstallOutboxCollectionName).UpdateOne(
		ctx,
		bson.M{"_id": enrollmentID},
		bson.M{"$setOnInsert": setOnInsert},
		options.UpdateOne().SetUpsert(true),
	)
	return err
}

// cancelPendingNodeInvitations invalidates pre-revoke invitations and deletes
// their replay escrow secrets while retaining redeemed invitation history.
func (s *MongoEnrollmentStore) cancelPendingNodeInvitations(ctx context.Context, nodeID string) error {
	invites := s.database.Collection(invitationsCollectionName)
	cursor, err := invites.Find(ctx, bson.M{"node_id": nodeID, "status": string(domain.InvitationPending)})
	if err != nil {
		return err
	}
	defer func() { _ = cursor.Close(ctx) }()

	var pending []invitationRecord
	if err := cursor.All(ctx, &pending); err != nil {
		return err
	}
	for _, invite := range pending {
		result, err := invites.UpdateOne(
			ctx,
			bson.M{"_id": invite.ID, "status": string(domain.InvitationPending)},
			bson.M{"$set": bson.M{"status": string(domain.InvitationCancelled)}},
		)
		if err != nil {
			return err
		}
		if result.ModifiedCount != 1 {
			return domain.ErrEnrollmentConflict
		}
		if _, err := s.database.Collection(invitationEscrowName).DeleteOne(ctx, bson.M{"_id": invite.InvitationID}); err != nil {
			return err
		}
	}
	return nil
}
