package mongodb

import (
	"context"
	"errors"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readconcern"
)

// Recover returns the original result only while its proof, Agent, Enrollment,
// and exact credential pair are valid. Snapshot reads keep the checks consistent
// with each other; a subsequent revocation still fences runtime authentication.
func (s *MongoEnrollmentStore) Recover(ctx context.Context, attemptID, agentIDRaw, recoveryProofHash string) (domain.EnrollmentResult, error) {
	agentID, err := domain.ParseAgentID(agentIDRaw)
	if err != nil {
		return domain.EnrollmentResult{}, domain.ErrEnrollmentRecoveryRejected
	}
	session, err := s.client.StartSession()
	if err != nil {
		return domain.EnrollmentResult{}, errEnrollmentStoreUnavailable
	}
	defer session.EndSession(ctx)
	value, err := session.WithTransaction(ctx, func(txCtx context.Context) (any, error) {
		var prior attemptRecord
		err := s.database.Collection(attemptsCollectionName).FindOne(txCtx, bson.M{
			"attempt_id": attemptID, "agent_id": agentID.String(), "recovery_proof_hash": recoveryProofHash,
			"expires_at": bson.M{"$gt": s.clock()},
		}).Decode(&prior)
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, domain.ErrEnrollmentRecoveryRejected
		}
		if err != nil {
			return nil, err
		}
		return s.recoverActiveResult(txCtx, prior)
	}, options.Transaction().SetReadConcern(readconcern.Snapshot()))
	if errors.Is(err, domain.ErrEnrollmentRecoveryRejected) {
		return domain.EnrollmentResult{}, err
	}
	if err != nil {
		return domain.EnrollmentResult{}, errEnrollmentStoreUnavailable
	}
	result, ok := value.(domain.EnrollmentResult)
	if !ok {
		return domain.EnrollmentResult{}, errEnrollmentStoreUnavailable
	}
	return result, nil
}

// recoverActiveResult is shared by explicit recovery and exchange replay.
func (s *MongoEnrollmentStore) recoverActiveResult(ctx context.Context, prior attemptRecord) (domain.EnrollmentResult, error) {
	rejected := domain.ErrEnrollmentRecoveryRejected
	if prior.EnrollmentID == "" {
		return domain.EnrollmentResult{}, rejected
	}
	result, err := s.openResult(prior.ResultCiphertext, []byte(prior.AttemptID))
	if err != nil {
		return domain.EnrollmentResult{}, errEnrollmentStoreUnavailable
	}
	if result.AgentID != prior.AgentID || result.CredentialID != prior.CredentialID || result.AgentID == "" || result.NodeID == "" || result.CredentialID == "" || len(result.Credential) < 32 ||
		result.OTLPCredential == nil || result.OTLPCredential.ID == "" || result.OTLPCredential.ID == result.CredentialID || len(result.OTLPCredential.Token) < 32 || result.OTLPCredential.Scope != string(domain.ScopeOTLPWrite) {
		return domain.EnrollmentResult{}, rejected
	}
	exists, err := s.agents.exists(ctx, prior.AgentID)
	if err != nil {
		return domain.EnrollmentResult{}, err
	}
	if !exists {
		return domain.EnrollmentResult{}, rejected
	}
	var invite invitationRecord
	err = s.database.Collection(invitationsCollectionName).FindOne(ctx, bson.M{
		"token_hash":    prior.InvitationTokenHash,
		"status":        string(domain.InvitationRedeemed),
		"agent_id":      prior.AgentID,
		"enrollment_id": prior.EnrollmentID,
		"credential_id": prior.CredentialID,
		"node_id":       result.NodeID,
	}).Decode(&invite)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return domain.EnrollmentResult{}, rejected
	}
	if err != nil {
		return domain.EnrollmentResult{}, err
	}
	if invite.InvitationID == "" {
		return domain.EnrollmentResult{}, rejected
	}
	var enrollment enrollmentRecord
	err = s.database.Collection(enrollmentsCollectionName).FindOne(ctx, bson.M{
		"_id":           prior.EnrollmentID,
		"agent_id":      prior.AgentID,
		"invitation_id": invite.InvitationID,
		"node_id":       result.NodeID,
		"status":        string(domain.EnrollmentActive),
	}).Decode(&enrollment)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return domain.EnrollmentResult{}, rejected
	}
	if err != nil {
		return domain.EnrollmentResult{}, err
	}

	var opamp, otlp credentialRecord
	for _, target := range []struct {
		id    string
		scope domain.CredentialScope
		dest  *credentialRecord
	}{
		{result.CredentialID, domain.ScopeOpAMPConnect, &opamp},
		{result.OTLPCredential.ID, domain.ScopeOTLPWrite, &otlp},
	} {
		err := s.credentials.collection.FindOne(ctx, bson.M{
			"_id":           target.id,
			"enrollment_id": prior.EnrollmentID,
			"agent_id":      prior.AgentID,
			"scope":         string(target.scope),
			"status":        string(domain.CredentialActive),
		}).Decode(target.dest)
		if errors.Is(err, mongo.ErrNoDocuments) {
			return domain.EnrollmentResult{}, rejected
		}
		if err != nil {
			return domain.EnrollmentResult{}, err
		}
	}
	now := s.clock()
	if opamp.CredentialHash != digest(result.Credential) || otlp.CredentialHash != digest(result.OTLPCredential.Token) ||
		(opamp.ExpiresAt != nil && !opamp.ExpiresAt.After(now)) || otlp.ExpiresAt == nil || !otlp.ExpiresAt.After(now) ||
		result.OTLPCredential.ExpiresAt == nil || !result.OTLPCredential.ExpiresAt.After(now) || !prior.ExpiresAt.After(now) {
		return domain.EnrollmentResult{}, rejected
	}
	result.InvitationID = invite.InvitationID
	return result, nil
}
