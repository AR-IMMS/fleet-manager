package mongodb

import (
	"context"
	"errors"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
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
			if stored.OperationID != invitation.OperationID || stored.Fingerprint != invitation.Fingerprint {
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
		if err := s.touchOpenGate(txCtx, invitation.NodeID, ""); err != nil {
			return nil, err
		}
		stored = invitationRecord{
			ID: invitation.OperationID, OperationID: invitation.OperationID,
			CorePrincipalID: invitation.CorePrincipalID,
			IdempotencyHash: invitation.IdempotencyHash, Fingerprint: invitation.Fingerprint,
			ActorID: invitation.ActorID, NodeID: invitation.NodeID, InvitationID: invitation.InvitationID,
			TokenHash: tokenDigest(invitation.Secret),
			Status:    string(invitation.Status), ExpiresAt: invitation.ExpiresAt,
		}
		if _, insertErr := collection.InsertOne(txCtx, stored); insertErr != nil {
			if mongo.IsDuplicateKeyError(insertErr) {
				// Resolve a concurrent insert after the transaction aborts. The
				// winner is canonical for this principal/key; the caller below
				// still checks its operation and normalized request fingerprint.
				return nil, insertErr
			}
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
				if stored.OperationID != invitation.OperationID || stored.Fingerprint != invitation.Fingerprint {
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
			if errors.Is(err, domain.ErrInvitationRejected) || errors.Is(err, domain.ErrEnrollmentConflict) {
				return domain.EnrollmentInvitation{}, err
			}
			return domain.EnrollmentInvitation{}, errEnrollmentStoreUnavailable
		}
	}
	if stored.OperationID != invitation.OperationID || stored.Fingerprint != invitation.Fingerprint {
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

// CancelInvitation atomically cancels an unconsumed invitation and erases its replay secret.
func (s *MongoEnrollmentStore) CancelInvitation(ctx context.Context, invitationID, operationID string) error {
	session, err := s.client.StartSession()
	if err != nil {
		return errEnrollmentStoreUnavailable
	}
	defer session.EndSession(ctx)
	_, err = session.WithTransaction(ctx, func(txCtx context.Context) (any, error) {
		invites := s.database.Collection(invitationsCollectionName)
		var invitation invitationRecord
		if findErr := invites.FindOne(txCtx, bson.M{"invitation_id": invitationID}).Decode(&invitation); errors.Is(findErr, mongo.ErrNoDocuments) {
			return nil, domain.ErrEnrollmentNotFound
		} else if findErr != nil {
			return nil, findErr
		}
		if invitation.OperationID != operationID {
			return nil, domain.ErrEnrollmentConflict
		}
		switch invitation.Status {
		case string(domain.InvitationCancelled), string(domain.InvitationExpired):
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
		return nil, nil
	})
	if err != nil {
		if errors.Is(err, domain.ErrEnrollmentNotFound) || errors.Is(err, domain.ErrEnrollmentConflict) {
			return err
		}
		return errEnrollmentStoreUnavailable
	}
	return nil
}
