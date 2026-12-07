package mongodb

import (
	"context"
	"errors"
	"strings"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

var _ port.UnlinkStore = (*MongoEnrollmentStore)(nil)

// UnlinkInstallation commits all technical unlink effects under the acquired
// gate. A historical retry returns success only for the original target and
// never touches a newer gate or enrollment. The gate stays closed until Core
// commits its business projection and explicitly completes the transition.
func (s *MongoEnrollmentStore) UnlinkInstallation(ctx context.Context, cmd port.UnlinkInstallationCommand) error {
	if ctx == nil || cmd.GateVersion <= 0 {
		return domain.ErrEnrollmentConflict
	}
	if _, err := domain.ParseAgentID(cmd.AgentID); err != nil {
		return domain.ErrEnrollmentConflict
	}
	for _, id := range []string{cmd.OperationID, cmd.NodeID} {
		if id == "" || strings.TrimSpace(id) != id {
			return domain.ErrEnrollmentConflict
		}
	}
	if !domain.IsValidUUIDv4(cmd.ExpectedBindingID) {
		return domain.ErrEnrollmentConflict
	}
	if err := durabilityFault(ctx, s.database.Name(), cmd.OperationID, "unlink", "before-transaction"); err != nil {
		return err
	}
	_, err := s.runGateTransaction(ctx, func(tx context.Context) (any, error) {
		if err := s.unlinkInTransaction(tx, cmd); err != nil {
			return nil, err
		}
		return nil, durabilityFault(tx, s.database.Name(), cmd.OperationID, "unlink", "before-commit")
	})
	if err != nil {
		return err
	}
	return durabilityFault(ctx, s.database.Name(), cmd.OperationID, "unlink", "after-commit")
}

// unlinkInTransaction shares the caller's transaction with the credential
// adapter. Raw driver errors must reach WithTransaction for retry handling.
func (s *MongoEnrollmentStore) unlinkInTransaction(ctx context.Context, cmd port.UnlinkInstallationCommand) error {
	ops := s.database.Collection(gateOperationsName)
	var op gateOperationRecord
	err := ops.FindOne(ctx, bson.M{"_id": cmd.OperationID}).Decode(&op)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return domain.ErrEnrollmentNotFound
	}
	if err != nil {
		return err
	}
	if op.Kind != gateOperationTransition || op.NodeID != cmd.NodeID || op.Transition == nil ||
		op.Transition.Version != cmd.GateVersion || op.Transition.ActiveInstallationID != cmd.AgentID || op.Transition.ActiveBindingID != cmd.ExpectedBindingID {
		return domain.ErrEnrollmentConflict
	}
	if op.Unlinked {
		return nil
	}
	if op.Completion != nil {
		return domain.ErrEnrollmentConflict
	}
	gates := s.database.Collection(gatesCollectionName)
	fence := bson.M{"_id": cmd.NodeID, "pending_operation_id": cmd.OperationID, "version": cmd.GateVersion, "status": string(domain.EnrollmentGateClosed)}
	var gate gateRecord
	err = gates.FindOne(ctx, fence).Decode(&gate)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return domain.ErrEnrollmentConflict
	}
	if err != nil {
		return err
	}
	// Never release an ambiguous binding, even if its credential pair is valid.
	if len(gate.BoundAgentIDs) != 1 || gate.BoundAgentIDs[0] != cmd.AgentID {
		return domain.ErrEnrollmentConflict
	}
	var enrollment enrollmentRecord
	err = s.database.Collection(enrollmentsCollectionName).FindOne(ctx, bson.M{"_id": cmd.ExpectedBindingID}).Decode(&enrollment)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return domain.ErrEnrollmentNotFound
	}
	if err != nil {
		return err
	}
	if enrollment.AgentID != cmd.AgentID || enrollment.NodeID != cmd.NodeID {
		return domain.ErrEnrollmentConflict
	}
	// An unexpected active enrollment means the snapshot no longer represents the
	// Node. A previously revoked exact generation may still be safely released.
	count, err := s.database.Collection(enrollmentsCollectionName).CountDocuments(
		ctx,
		bson.M{"node_id": cmd.NodeID, "status": string(domain.EnrollmentActive), "_id": bson.M{"$ne": enrollment.ID}},
	)
	if err != nil {
		return err
	}
	if count != 0 {
		return domain.ErrEnrollmentConflict
	}
	if err := s.credentials.revokeEnrollmentInTransaction(ctx, port.RevokeEnrollmentCommand{
		AgentID: cmd.AgentID, NodeID: cmd.NodeID, ExpectedBindingID: cmd.ExpectedBindingID,
	}); err != nil {
		return err
	}
	result, err := gates.UpdateOne(ctx, fence, bson.M{"$pull": bson.M{"bound_agent_ids": cmd.AgentID}})
	if err != nil {
		return err
	}
	if result.ModifiedCount != 1 {
		return domain.ErrEnrollmentConflict
	}
	if err := s.cancelPendingNodeInvitations(ctx, cmd.NodeID); err != nil {
		return err
	}
	result, err = ops.UpdateOne(ctx, bson.M{"_id": cmd.OperationID, "unlinked": bson.M{"$ne": true}, "completion": bson.M{"$exists": false}}, bson.M{"$set": bson.M{"unlinked": true}})
	if err != nil {
		return err
	}
	if result.ModifiedCount != 1 {
		return domain.ErrEnrollmentConflict
	}
	return nil
}

// cancelPendingNodeInvitations invalidates pre-unlink tokens and removes their
// replay secrets. Gate ownership prevents new invitations from being created
// concurrently; redeemed invitation history is retained.
func (s *MongoEnrollmentStore) cancelPendingNodeInvitations(ctx context.Context, nodeID string) error {
	invites := s.database.Collection(invitationsCollectionName)
	filter := bson.M{"node_id": nodeID, "status": string(domain.InvitationPending)}
	cursor, err := invites.Find(ctx, filter)
	if err != nil {
		return err
	}
	defer func() { _ = cursor.Close(ctx) }()
	var pending []invitationRecord
	if err := cursor.All(ctx, &pending); err != nil {
		return err
	}
	for _, invite := range pending {
		result, err := invites.UpdateOne(ctx, bson.M{"_id": invite.ID, "status": string(domain.InvitationPending)}, bson.M{"$set": bson.M{"status": string(domain.InvitationCancelled)}})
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
