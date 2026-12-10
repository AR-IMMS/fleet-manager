package mongodb

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readconcern"
)

// Enroll atomically consumes a valid invitation, registers or authorizes the
// Agent, creates an immutable Enrollment and scoped Credential pair, and stores
// an encrypted result for retry or recovery.
func (s *MongoEnrollmentStore) Enroll(ctx context.Context, attempt domain.EnrollmentAttempt) (domain.EnrollmentResult, error) {
	agentID, agentIDErr := domain.ParseAgentID(attempt.AgentID)
	if agentIDErr != nil || attempt.AttemptID == "" || strings.TrimSpace(attempt.AttemptID) != attempt.AttemptID ||
		attempt.EnrollmentID == "" || strings.TrimSpace(attempt.EnrollmentID) != attempt.EnrollmentID ||
		attempt.Result.CredentialID == "" || attempt.Result.Credential == "" ||
		attempt.Result.OTLPCredential == nil || attempt.Result.OTLPCredential.ID == "" || len(attempt.Result.OTLPCredential.Token) < 32 ||
		attempt.Result.OTLPCredential.Scope != string(domain.ScopeOTLPWrite) || attempt.Result.OTLPCredential.ID == attempt.Result.CredentialID ||
		attempt.Result.OTLPCredential.Token == attempt.Result.Credential || !attempt.RecoveryUntil.After(s.clock()) {
		return domain.EnrollmentResult{}, domain.ErrInvitationRejected
	}
	result := attempt.Result
	result.EnrollmentID = attempt.EnrollmentID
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
			return s.recoverActiveResult(txCtx, prior)
		}
		if !errors.Is(readErr, mongo.ErrNoDocuments) {
			return nil, readErr
		}
		invite, findErr := s.findPendingInvitation(txCtx, attempt.InvitationTokenHash)
		if findErr != nil {
			return nil, findErr
		}
		now := s.clock()
		if err := s.authorizeAndEnsureAgent(txCtx, invite, agentID); err != nil {
			return nil, err
		}
		if err := s.touchOpenGate(txCtx, invite.NodeID, attempt.AgentID); err != nil {
			return nil, err
		}
		if err := s.redeemInvitation(txCtx, invite, attempt.AgentID, attempt.EnrollmentID, result.CredentialID); err != nil {
			return nil, err
		}
		if _, err := s.database.Collection(enrollmentsCollectionName).InsertOne(txCtx, enrollmentRecord{
			ID:           attempt.EnrollmentID,
			AgentID:      attempt.AgentID,
			InvitationID: invite.InvitationID,
			NodeID:       invite.NodeID,
			Status:       string(domain.EnrollmentActive),
			EnrolledAt:   now,
		}); err != nil {
			if mongo.IsDuplicateKeyError(err) {
				return nil, domain.ErrEnrollmentConflict
			}
			return nil, err
		}
		result.NodeID = invite.NodeID
		if err := s.credentials.insertEnrollmentCredential(
			txCtx, attempt.EnrollmentID, agentID, result.CredentialID, result.Credential, domain.ScopeOpAMPConnect, now, nil,
		); err != nil {
			return nil, err
		}
		if err := s.credentials.insertEnrollmentCredential(
			txCtx, attempt.EnrollmentID, agentID, result.OTLPCredential.ID, result.OTLPCredential.Token, domain.ScopeOTLPWrite, now, result.OTLPCredential.ExpiresAt,
		); err != nil {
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
			AttemptID: attempt.AttemptID, AgentID: attempt.AgentID, EnrollmentID: attempt.EnrollmentID,
			CredentialID: result.CredentialID, InvitationTokenHash: attempt.InvitationTokenHash,
			RecoveryProofHash: attempt.RecoveryProofHash, ResultCiphertext: resultCiphertext,
			CreatedAt: now, ExpiresAt: attempt.RecoveryUntil,
		})
		if insertErr != nil {
			return nil, domain.ErrEnrollmentConflict
		}
		if err := s.appendEnrollmentCompleted(txCtx, invite, attempt.AgentID, attempt.EnrollmentID); err != nil {
			return nil, err
		}
		return result, nil
	}, options.Transaction().SetReadConcern(readconcern.Snapshot()))
	if err != nil {
		if errors.Is(err, domain.ErrEnrollmentConflict) || errors.Is(err, domain.ErrInvitationRejected) ||
			errors.Is(err, domain.ErrInvitationExpired) || errors.Is(err, domain.ErrEnrollmentRecoveryRejected) {
			return domain.EnrollmentResult{}, err
		}
		return domain.EnrollmentResult{}, errEnrollmentStoreUnavailable
	}
	enrolled, ok := transactionResult.(domain.EnrollmentResult)
	if !ok {
		return domain.EnrollmentResult{}, errEnrollmentStoreUnavailable
	}
	return enrolled, nil
}

func (s *MongoEnrollmentStore) findPendingInvitation(ctx context.Context, tokenHash string) (invitationRecord, error) {
	invites := s.database.Collection(invitationsCollectionName)
	now := s.clock()
	var invite invitationRecord
	activeFilter := bson.M{"token_hash": tokenHash, "status": string(domain.InvitationPending), "expires_at": bson.M{"$gt": now}}
	err := invites.FindOne(ctx, activeFilter).Decode(&invite)
	if err == nil {
		return invite, nil
	}
	if !errors.Is(err, mongo.ErrNoDocuments) {
		return invitationRecord{}, err
	}
	var expired invitationRecord
	pendingFilter := bson.M{"token_hash": tokenHash, "status": string(domain.InvitationPending)}
	if expiredErr := invites.FindOne(ctx, pendingFilter).Decode(&expired); errors.Is(expiredErr, mongo.ErrNoDocuments) {
		return invitationRecord{}, domain.ErrInvitationRejected
	} else if expiredErr != nil {
		return invitationRecord{}, expiredErr
	}
	if !expired.ExpiresAt.After(now) {
		return invitationRecord{}, domain.ErrInvitationExpired
	}
	return invitationRecord{}, domain.ErrInvitationRejected
}

func (s *MongoEnrollmentStore) authorizeAndEnsureAgent(ctx context.Context, invite invitationRecord, agentID domain.AgentID) error {
	if invite.TargetAgentID != "" {
		if agentID.String() != invite.TargetAgentID {
			return domain.ErrInvitationRejected
		}
		return s.validateTargetedReenrollment(ctx, agentID.String(), invite.NodeID, domain.ErrEnrollmentConflict)
	}
	exists, err := s.agents.exists(ctx, agentID.String())
	if err != nil {
		return err
	}
	if exists {
		return domain.ErrEnrollmentConflict
	}
	if err := s.agents.insert(ctx, domain.Agent{ID: agentID, RegisteredAt: s.clock()}); err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return domain.ErrEnrollmentConflict
		}
		return err
	}
	return nil
}

func (s *MongoEnrollmentStore) redeemInvitation(ctx context.Context, invite invitationRecord, agentID, enrollmentID, credentialID string) error {
	invites := s.database.Collection(invitationsCollectionName)
	updateResult, updateErr := invites.UpdateOne(
		ctx,
		bson.M{"_id": invite.ID, "status": string(domain.InvitationPending), "expires_at": bson.M{"$gt": s.clock()}},
		bson.M{"$set": bson.M{
			"status":        string(domain.InvitationRedeemed),
			"agent_id":      agentID,
			"enrollment_id": enrollmentID,
			"credential_id": credentialID,
		}},
	)
	if updateErr != nil {
		return updateErr
	}
	if updateResult.MatchedCount != 1 {
		var current invitationRecord
		lookupErr := invites.FindOne(ctx, bson.M{"_id": invite.ID}).Decode(&current)
		if errors.Is(lookupErr, mongo.ErrNoDocuments) || (lookupErr == nil && current.Status != string(domain.InvitationPending)) {
			return domain.ErrInvitationRejected
		}
		if lookupErr != nil {
			return lookupErr
		}
		if !current.ExpiresAt.After(s.clock()) {
			return domain.ErrInvitationExpired
		}
		return domain.ErrEnrollmentConflict
	}
	if _, deleteErr := s.database.Collection(invitationEscrowName).DeleteOne(ctx, bson.M{"_id": invite.InvitationID}); deleteErr != nil {
		return deleteErr
	}
	return nil
}

func tokenDigest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}
