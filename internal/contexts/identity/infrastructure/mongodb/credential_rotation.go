package mongodb

import (
	"context"
	"errors"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readconcern"
)

var _ port.OTLPCredentialRotator = (*MongoCredentialStore)(nil)

// RotateOTLPCredential atomically revokes any existing active otlp.write
// credential for (agentID, enrollmentID) and issues a replacement credential.
func (v *MongoCredentialStore) RotateOTLPCredential(
	ctx context.Context,
	agentID domain.AgentID,
	enrollmentID, credentialID, token string,
	issuedAt, expiresAt time.Time,
) error {
	if ctx == nil || v.client == nil || v.collection == nil || v.enrollments == nil || v.agents == nil {
		return domain.ErrIdentityUnavailable
	}
	if !agentID.Valid() || enrollmentID == "" || credentialID == "" || len(token) < 32 || issuedAt.IsZero() || !expiresAt.After(issuedAt) {
		return errInvalidCredentialRecord
	}

	session, err := v.client.StartSession()
	if err != nil {
		return domain.ErrIdentityUnavailable
	}
	defer session.EndSession(ctx)

	_, err = session.WithTransaction(ctx, func(txCtx context.Context) (any, error) {
		if err := v.verifyActiveTrust(txCtx, agentID.String(), enrollmentID, domain.ErrCredentialRejected); err != nil {
			return nil, err
		}
		if _, err := v.collection.UpdateMany(
			txCtx,
			bson.M{
				"enrollment_id": enrollmentID,
				"agent_id":      agentID.String(),
				"scope":         string(domain.ScopeOTLPWrite),
				"status":        string(domain.CredentialActive),
			},
			bson.M{
				"$set": bson.M{
					"status":     string(domain.CredentialRevoked),
					"revoked_at": issuedAt.UTC(),
				},
			},
		); err != nil {
			return nil, err
		}
		exp := expiresAt.UTC()
		if err := v.insertEnrollmentCredential(
			txCtx,
			enrollmentID,
			agentID,
			credentialID,
			token,
			domain.ScopeOTLPWrite,
			issuedAt.UTC(),
			&exp,
		); err != nil {
			return nil, err
		}
		return nil, nil
	}, options.Transaction().SetReadConcern(readconcern.Snapshot()))
	if err != nil {
		if errors.Is(err, domain.ErrCredentialRejected) {
			return domain.ErrCredentialRejected
		}
		if errors.Is(err, domain.ErrEnrollmentConflict) {
			return domain.ErrEnrollmentConflict
		}
		return domain.ErrIdentityUnavailable
	}
	return nil
}
