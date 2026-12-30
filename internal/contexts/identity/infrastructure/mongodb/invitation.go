package mongodb

import (
	"context"
	"errors"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// CreateInvitation stores a pending invitation or returns its canonical result
// for an identical idempotent retry.
func (s *MongoEnrollmentStore) CreateInvitation(ctx context.Context, invitation domain.EnrollmentInvitation) (domain.EnrollmentInvitation, error) {
	if err := invitation.Validate(); err != nil {
		return domain.EnrollmentInvitation{}, err
	}
	ciphertext, err := s.seal([]byte(invitation.Secret), []byte(invitation.InvitationID))
	if err != nil {
		return domain.EnrollmentInvitation{}, errEnrollmentStoreUnavailable
	}
	var stored invitationRecord
	var storedSecret string
	replayed := false
	session, err := s.client.StartSession()
	if err != nil {
		return domain.EnrollmentInvitation{}, errEnrollmentStoreUnavailable
	}
	defer session.EndSession(ctx)
	_, err = session.WithTransaction(ctx, func(txCtx context.Context) (any, error) {
		collection := s.database.Collection(invitationsCollectionName)
		filter := bson.M{"core_principal_id": invitation.CorePrincipalID, "idempotency_hash": invitation.IdempotencyHash}
		if findErr := collection.FindOne(txCtx, filter).Decode(&stored); findErr == nil {
			if stored.Fingerprint != invitation.Fingerprint {
				return nil, domain.ErrEnrollmentConflict
			}
			var escrow invitationEscrow
			if escrowErr := s.database.Collection(invitationEscrowName).FindOne(txCtx, bson.M{"_id": stored.InvitationID, "expires_at": bson.M{"$gt": s.clock()}}).Decode(&escrow); escrowErr != nil {
				return nil, domain.ErrInvitationRejected
			}
			storedSecret = escrow.Ciphertext
			replayed = true
			return stored, nil
		} else if !errors.Is(findErr, mongo.ErrNoDocuments) {
			return nil, findErr
		}
		if invitation.TargetAgentID != "" {
			if err := s.validateTargetedReenrollment(txCtx, invitation.TargetAgentID.String(), invitation.NodeID, domain.ErrEnrollmentNotFound); err != nil {
				return nil, err
			}
		}
		var existingActive invitationRecord
		activeFilter := bson.M{
			"node_id":    invitation.NodeID,
			"status":     string(domain.InvitationPending),
			"expires_at": bson.M{"$gt": s.clock()},
		}
		activeErr := collection.FindOne(
			txCtx,
			activeFilter,
			options.FindOne().SetSort(bson.D{{Key: "expires_at", Value: -1}, {Key: "_id", Value: -1}}),
		).Decode(&existingActive)
		if activeErr == nil {
			existingID := existingActive.InvitationID
			if existingID == "" {
				existingID = existingActive.ID
			}
			return nil, &domain.ActiveInvitationExistsError{
				ExistingInvitationID: existingID,
				ExpiresAt:            existingActive.ExpiresAt.UTC(),
			}
		} else if !errors.Is(activeErr, mongo.ErrNoDocuments) {
			return nil, activeErr
		}
		stored = invitationRecord{
			ID:              invitation.InvitationID,
			CorePrincipalID: invitation.CorePrincipalID,
			IdempotencyHash: invitation.IdempotencyHash, Fingerprint: invitation.Fingerprint,
			ActorID: invitation.ActorID, NodeID: invitation.NodeID, TargetAgentID: invitation.TargetAgentID.String(),
			InvitationID: invitation.InvitationID,
			TokenHash:    tokenDigest(invitation.Secret),
			Status:       string(invitation.Status), ExpiresAt: invitation.ExpiresAt,
			CreatedAt: s.clock(),
		}
		if _, insertErr := collection.InsertOne(txCtx, stored); insertErr != nil {
			// Resolve a concurrent insert after the transaction aborts. The
			// winner is canonical for this principal/key; the caller below
			// still checks its operation and normalized request fingerprint.
			return nil, insertErr
		}
		if _, insertErr := s.database.Collection(invitationEscrowName).InsertOne(txCtx, invitationEscrow{
			InvitationID: invitation.InvitationID, Ciphertext: ciphertext, ExpiresAt: invitation.ExpiresAt,
		}); insertErr != nil {
			return nil, insertErr
		}
		storedSecret = ciphertext
		return stored, nil
	})
	if err != nil {
		if mongo.IsDuplicateKeyError(err) {
			collection := s.database.Collection(invitationsCollectionName)
			filter := bson.M{"core_principal_id": invitation.CorePrincipalID, "idempotency_hash": invitation.IdempotencyHash}
			if findErr := collection.FindOne(ctx, filter).Decode(&stored); findErr == nil {
				if stored.Fingerprint != invitation.Fingerprint {
					return domain.EnrollmentInvitation{}, domain.ErrEnrollmentConflict
				}
				var escrow invitationEscrow
				if escrowErr := s.database.Collection(invitationEscrowName).FindOne(ctx, bson.M{"_id": stored.InvitationID, "expires_at": bson.M{"$gt": s.clock()}}).Decode(&escrow); escrowErr != nil {
					if errors.Is(escrowErr, mongo.ErrNoDocuments) {
						return domain.EnrollmentInvitation{}, domain.ErrInvitationRejected
					}
					return domain.EnrollmentInvitation{}, errEnrollmentStoreUnavailable
				}
				storedSecret = escrow.Ciphertext
				replayed = true
			} else if errors.Is(findErr, mongo.ErrNoDocuments) {
				// A duplicate on another unique key (for example an operation
				// ID collision) is not an idempotent replay.
				return domain.EnrollmentInvitation{}, domain.ErrEnrollmentConflict
			} else {
				return domain.EnrollmentInvitation{}, errEnrollmentStoreUnavailable
			}
		} else {
			if errors.Is(err, domain.ErrInvitationRejected) || errors.Is(err, domain.ErrEnrollmentConflict) || errors.Is(err, domain.ErrEnrollmentNotFound) {
				return domain.EnrollmentInvitation{}, err
			}
			return domain.EnrollmentInvitation{}, errEnrollmentStoreUnavailable
		}
	}
	if stored.Fingerprint != invitation.Fingerprint {
		return domain.EnrollmentInvitation{}, domain.ErrEnrollmentConflict
	}
	if storedSecret == "" {
		return domain.EnrollmentInvitation{}, domain.ErrInvitationRejected
	}
	secret, err := s.open(storedSecret, []byte(stored.InvitationID))
	if err != nil {
		return domain.EnrollmentInvitation{}, errEnrollmentStoreUnavailable
	}
	invitation.InvitationID = stored.InvitationID
	invitation.Secret = string(secret)
	invitation.Status = domain.EnrollmentInvitationStatus(stored.Status)
	invitation.ExpiresAt = stored.ExpiresAt
	invitation.Replayed = replayed
	return invitation, nil
}

// validateTargetedReenrollment enforces same-Node revoked Agent re-enrollment for
// both targeted and ordinary invitations: the Agent must already exist, have no
// active enrollment, and have its most recent enrollment revoked on the same Node.
func (s *MongoEnrollmentStore) validateTargetedReenrollment(ctx context.Context, agentID, nodeID string, missingAgentErr error) error {
	exists, err := s.agents.exists(ctx, agentID)
	if err != nil {
		return err
	}
	if !exists {
		return missingAgentErr
	}
	enrollments := s.database.Collection(enrollmentsCollectionName)
	activeCount, err := enrollments.CountDocuments(ctx, bson.M{"agent_id": agentID, "status": string(domain.EnrollmentActive)})
	if err != nil {
		return err
	}
	if activeCount > 0 {
		return domain.ErrEnrollmentConflict
	}
	var latest enrollmentRecord
	err = enrollments.FindOne(
		ctx,
		bson.M{"agent_id": agentID},
		options.FindOne().SetSort(bson.D{{Key: "enrolled_at", Value: -1}, {Key: "_id", Value: -1}}),
	).Decode(&latest)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return domain.ErrEnrollmentConflict
	}
	if err != nil {
		return err
	}
	if latest.Status != string(domain.EnrollmentRevoked) || latest.NodeID != nodeID {
		return domain.ErrEnrollmentConflict
	}
	return nil
}

// CancelInvitation atomically cancels an unconsumed invitation, erases its replay secret,
// and returns the invitation metadata including NodeID and whether its status changed.
func (s *MongoEnrollmentStore) CancelInvitation(ctx context.Context, invitationID string) (domain.CancelledInvitation, error) {
	session, err := s.client.StartSession()
	if err != nil {
		return domain.CancelledInvitation{}, errEnrollmentStoreUnavailable
	}
	defer session.EndSession(ctx)
	var cancelled domain.CancelledInvitation
	_, err = session.WithTransaction(ctx, func(txCtx context.Context) (any, error) {
		invites := s.database.Collection(invitationsCollectionName)
		var invitation invitationRecord
		if findErr := invites.FindOne(txCtx, bson.M{"invitation_id": invitationID}).Decode(&invitation); errors.Is(findErr, mongo.ErrNoDocuments) {
			return nil, domain.ErrEnrollmentNotFound
		} else if findErr != nil {
			return nil, findErr
		}
		switch invitation.Status {
		case string(domain.InvitationCancelled), string(domain.InvitationExpired):
			cancelled = domain.CancelledInvitation{
				InvitationID: invitation.InvitationID,
				NodeID:       invitation.NodeID,
				Status:       domain.EnrollmentInvitationStatus(invitation.Status),
				Changed:      false,
			}
			return nil, nil
		case string(domain.InvitationRedeemed):
			return nil, domain.ErrEnrollmentConflict
		case string(domain.InvitationPending):
		default:
			return nil, domain.ErrEnrollmentConflict
		}
		result, updateErr := invites.UpdateOne(txCtx, bson.M{"_id": invitation.ID, "status": string(domain.InvitationPending)}, bson.M{"$set": bson.M{"status": string(domain.InvitationCancelled)}})
		if updateErr != nil {
			return nil, updateErr
		}
		if result.MatchedCount != 1 {
			return nil, domain.ErrEnrollmentConflict
		}
		if _, deleteErr := s.database.Collection(invitationEscrowName).DeleteOne(txCtx, bson.M{"_id": invitation.InvitationID}); deleteErr != nil {
			return nil, deleteErr
		}
		cancelled = domain.CancelledInvitation{
			InvitationID: invitation.InvitationID,
			NodeID:       invitation.NodeID,
			Status:       domain.InvitationCancelled,
			Changed:      true,
		}
		return nil, nil
	})
	if err != nil {
		if errors.Is(err, domain.ErrEnrollmentNotFound) || errors.Is(err, domain.ErrEnrollmentConflict) {
			return domain.CancelledInvitation{}, err
		}
		return domain.CancelledInvitation{}, errEnrollmentStoreUnavailable
	}
	return cancelled, nil
}
