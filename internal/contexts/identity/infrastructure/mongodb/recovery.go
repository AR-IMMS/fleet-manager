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

// Recover returns the original result only while its proof, escrow and exact
// credential pair are valid. Snapshot reads keep the checks consistent with
// each other; a subsequent revocation still fences runtime authentication.
func (s *MongoEnrollmentStore) Recover(ctx context.Context, attemptID, agentID, recoveryProofHash string) (domain.EnrollmentResult, error) {
	session, err := s.client.StartSession()
	if err != nil {
		return domain.EnrollmentResult{}, errEnrollmentStoreUnavailable
	}
	defer session.EndSession(ctx)
	value, err := session.WithTransaction(ctx, func(txCtx context.Context) (any, error) {
		var prior attemptRecord
		err := s.database.Collection(attemptsCollectionName).FindOne(txCtx, bson.M{
			"attempt_id": attemptID, "agent_id": agentID, "recovery_proof_hash": recoveryProofHash,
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

// recoverActiveResult is shared by explicit recovery and exchange replay. The
// encrypted result identifies exact credential IDs, including for legacy pairs;
// never reconstruct a pair by querying only the Agent ID.
func (s *MongoEnrollmentStore) recoverActiveResult(ctx context.Context, prior attemptRecord) (domain.EnrollmentResult, error) {
	rejected := domain.ErrEnrollmentRecoveryRejected
	result, err := s.openResult(prior.ResultCiphertext, []byte(prior.AttemptID))
	if err != nil {
		return domain.EnrollmentResult{}, errEnrollmentStoreUnavailable
	}
	if result.AgentID != prior.AgentID || result.CredentialID != prior.CredentialID || result.AgentID == "" || result.NodeID == "" || result.CredentialID == "" || len(result.Credential) < 32 ||
		result.OTLPCredential == nil || result.OTLPCredential.ID == "" || result.OTLPCredential.ID == result.CredentialID || len(result.OTLPCredential.Token) < 32 || result.OTLPCredential.Scope != "otlp.write" {
		return domain.EnrollmentResult{}, rejected
	}
	var invite invitationRecord
	err = s.database.Collection(invitationsCollectionName).FindOne(ctx, bson.M{
		"token_hash": prior.InvitationTokenHash, "status": string(domain.InvitationRedeemed), "agent_id": prior.AgentID,
		"credential_id": prior.CredentialID, "node_id": result.NodeID,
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
	var opamp, otlp record
	for _, target := range []struct {
		id   string
		dest *record
	}{{result.CredentialID, &opamp}, {result.OTLPCredential.ID, &otlp}} {
		filter := bson.M{"credential_id": target.id, "agent_id": prior.AgentID, "status": "ACTIVE"}
		if target.dest == &opamp {
			filter["$or"] = opampScopeFilter()
		} else {
			filter["scope"] = "otlp.write"
		}
		err := s.credentials.collection.FindOne(ctx, filter).Decode(target.dest)
		if errors.Is(err, mongo.ErrNoDocuments) {
			return domain.EnrollmentResult{}, rejected
		}
		if err != nil {
			return domain.EnrollmentResult{}, err
		}
	}
	now := s.clock()
	if (opamp.Scope != "opamp.connect" && opamp.Scope != "") || otlp.Scope != "otlp.write" || opamp.NodeID != result.NodeID || otlp.NodeID != "" ||
		opamp.CredentialHash != digest(result.Credential) || otlp.CredentialHash != digest(result.OTLPCredential.Token) ||
		(opamp.ExpiresAt != nil && !opamp.ExpiresAt.After(now)) || otlp.ExpiresAt == nil || !otlp.ExpiresAt.After(now) ||
		result.OTLPCredential.ExpiresAt == nil || !result.OTLPCredential.ExpiresAt.After(now) || !prior.ExpiresAt.After(now) {
		return domain.EnrollmentResult{}, rejected
	}
	// Legacy pairs may be recovered only when both exact records are unpaired.
	// Mixed or mismatched enrollment IDs never authorize recovery.
	if opamp.EnrollmentID != otlp.EnrollmentID || (opamp.EnrollmentID != "" && opamp.EnrollmentID != invite.InvitationID) {
		return domain.EnrollmentResult{}, rejected
	}
	return result, nil
}
