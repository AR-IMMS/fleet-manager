package mongodb

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// Enroll atomically consumes a valid invitation, creates an identity credential,
// and stores an encrypted result for retry or recovery.
func (s *MongoEnrollmentStore) Enroll(ctx context.Context, attempt domain.EnrollmentAttempt) (domain.EnrollmentResult, error) {
	if attempt.AttemptID == "" || attempt.AgentID == "" || attempt.Result.CredentialID == "" || attempt.Result.Credential == "" ||
		attempt.Result.OTLPCredential == nil || attempt.Result.OTLPCredential.ID == "" || len(attempt.Result.OTLPCredential.Token) < 32 ||
		attempt.Result.OTLPCredential.Scope != "otlp.write" || attempt.Result.OTLPCredential.ID == attempt.Result.CredentialID ||
		attempt.Result.OTLPCredential.Token == attempt.Result.Credential || !attempt.RecoveryUntil.After(s.clock()) {
		return domain.EnrollmentResult{}, domain.ErrInvitationRejected
	}
	result := attempt.Result
	session, err := s.client.StartSession()
	if err != nil {
		return domain.EnrollmentResult{}, errEnrollmentStoreUnavailable
	}
	defer session.EndSession(ctx)
	transactionResult, err := session.WithTransaction(ctx, func(txCtx context.Context) (any, error) {
		attempts := s.database.Collection(attemptsCollectionName)
		var prior attemptRecord
		readErr := attempts.FindOne(txCtx, bson.M{"attempt_id": attempt.AttemptID}).Decode(&prior)
		if readErr == nil {
			if prior.AgentID != attempt.AgentID || prior.InvitationTokenHash != attempt.InvitationTokenHash || prior.RecoveryProofHash != attempt.RecoveryProofHash {
				return nil, domain.ErrEnrollmentConflict
			}
			if !prior.ExpiresAt.After(s.clock()) {
				return nil, domain.ErrEnrollmentRecoveryRejected
			}
			result, decodeErr := s.openResult(prior.ResultCiphertext, []byte(prior.AttemptID))
			return result, decodeErr
		}
		if !errors.Is(readErr, mongo.ErrNoDocuments) {
			return nil, readErr
		}
		invites := s.database.Collection(invitationsCollectionName)
		var invite invitationRecord
		now := s.clock()
		pendingInvitation := bson.M{"token_hash": attempt.InvitationTokenHash, "status": string(domain.InvitationPending)}
		activeInvitation := bson.M{"token_hash": attempt.InvitationTokenHash, "status": string(domain.InvitationPending), "expires_at": bson.M{"$gt": now}}
		if findErr := invites.FindOne(txCtx, activeInvitation).Decode(&invite); errors.Is(findErr, mongo.ErrNoDocuments) {
			var expired invitationRecord
			if expiredErr := invites.FindOne(txCtx, pendingInvitation).Decode(&expired); errors.Is(expiredErr, mongo.ErrNoDocuments) {
				return nil, domain.ErrInvitationRejected
			} else if expiredErr != nil {
				return nil, expiredErr
			}
			if !expired.ExpiresAt.After(now) {
				return nil, domain.ErrInvitationExpired
			}
			return nil, domain.ErrInvitationRejected
		} else if findErr != nil {
			return nil, findErr
		}
		if err := s.touchOpenGate(txCtx, invite.NodeID, attempt.AgentID); err != nil {
			return nil, err
		}
		updateResult, updateErr := invites.UpdateOne(txCtx, bson.M{"_id": invite.ID, "status": string(domain.InvitationPending), "expires_at": bson.M{"$gt": s.clock()}}, bson.M{"$set": bson.M{
			"status": string(domain.InvitationRedeemed), "agent_id": attempt.AgentID, "credential_id": result.CredentialID,
		}})
		if updateErr != nil {
			return nil, updateErr
		}
		if updateResult.MatchedCount != 1 {
			var current invitationRecord
			lookupErr := invites.FindOne(txCtx, bson.M{"_id": invite.ID}).Decode(&current)
			if errors.Is(lookupErr, mongo.ErrNoDocuments) {
				return nil, domain.ErrInvitationRejected
			}
			if lookupErr != nil {
				return nil, lookupErr
			}
			if current.Status != string(domain.InvitationPending) {
				return nil, domain.ErrInvitationRejected
			}
			if !current.ExpiresAt.After(s.clock()) {
				return nil, domain.ErrInvitationExpired
			}
			return nil, domain.ErrEnrollmentConflict
		}
		if _, deleteErr := s.database.Collection(invitationEscrowName).DeleteOne(txCtx, bson.M{"_id": invite.InvitationID}); deleteErr != nil {
			return nil, deleteErr
		}
		result.NodeID = invite.NodeID
		if err := s.credentials.storeEnrollmentCredential(txCtx, attempt.AgentID, invite.NodeID, result.CredentialID, result.Credential, "opamp.connect", invite.InvitationID, nil); err != nil {
			return nil, err
		}
		if err := s.credentials.storeEnrollmentCredential(txCtx, attempt.AgentID, "",
			result.OTLPCredential.ID, result.OTLPCredential.Token, "otlp.write", invite.InvitationID, result.OTLPCredential.ExpiresAt); err != nil {
			return nil, err
		}
		serialized, marshalErr := bson.Marshal(result)
		if marshalErr != nil {
			return nil, errEnrollmentStoreUnavailable
		}
		resultCiphertext, sealErr := s.seal(serialized, []byte(attempt.AttemptID))
		if sealErr != nil {
			return nil, errEnrollmentStoreUnavailable
		}
		_, insertErr := attempts.InsertOne(txCtx, attemptRecord{
			AttemptID: attempt.AttemptID, AgentID: attempt.AgentID, CredentialID: result.CredentialID,
			InvitationTokenHash: attempt.InvitationTokenHash, RecoveryProofHash: attempt.RecoveryProofHash,
			ResultCiphertext: resultCiphertext, CreatedAt: s.clock(), ExpiresAt: attempt.RecoveryUntil,
		})
		if insertErr != nil {
			return nil, domain.ErrEnrollmentConflict
		}
		return result, nil
	})
	if err != nil {
		if errors.Is(err, domain.ErrEnrollmentConflict) || errors.Is(err, domain.ErrInvitationRejected) || errors.Is(err, domain.ErrInvitationExpired) || errors.Is(err, domain.ErrEnrollmentRecoveryRejected) {
			return domain.EnrollmentResult{}, err
		}
		return domain.EnrollmentResult{}, errEnrollmentStoreUnavailable
	}
	result, ok := transactionResult.(domain.EnrollmentResult)
	if !ok {
		return domain.EnrollmentResult{}, errEnrollmentStoreUnavailable
	}
	return result, nil
}

func tokenDigest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// digestEnrollment provides a stable digest for schema-level secret lookup.

// Recover returns the same credential only for the original attempt and proof
// while its encrypted recovery escrow remains within its configured TTL.
func (s *MongoEnrollmentStore) Recover(ctx context.Context, attemptID, agentID, recoveryProofHash string) (domain.EnrollmentResult, error) {
	var prior attemptRecord
	err := s.database.Collection(attemptsCollectionName).FindOne(ctx, bson.M{
		"attempt_id": attemptID, "agent_id": agentID, "recovery_proof_hash": recoveryProofHash,
		"expires_at": bson.M{"$gt": s.clock()},
	}).Decode(&prior)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return domain.EnrollmentResult{}, domain.ErrEnrollmentRecoveryRejected
	}
	if err != nil {
		return domain.EnrollmentResult{}, errEnrollmentStoreUnavailable
	}
	result, err := s.openResult(prior.ResultCiphertext, []byte(prior.AttemptID))
	if err != nil {
		return domain.EnrollmentResult{}, errEnrollmentStoreUnavailable
	}
	return result, nil
}
