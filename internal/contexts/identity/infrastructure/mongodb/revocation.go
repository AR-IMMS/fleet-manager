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

var _ port.EnrollmentCredentialRevoker = (*MongoCredentialStore)(nil)

// RevokeEnrollment atomically revokes the exact enrollment generation and both
// scoped credentials in one transaction while retaining the canonical Agent and
// trust history. It never looks up the current active enrollment by Agent ID.
func (v *MongoCredentialStore) RevokeEnrollment(ctx context.Context, command port.RevokeEnrollmentCommand) error {
	if !validRevocationTarget(command) || ctx == nil {
		return domain.ErrEnrollmentConflict
	}
	if v.client == nil {
		return domain.ErrIdentityUnavailable
	}
	session, err := v.client.StartSession()
	if err != nil {
		return domain.ErrIdentityUnavailable
	}
	defer session.EndSession(ctx)
	_, err = session.WithTransaction(ctx, func(txCtx context.Context) (any, error) {
		return nil, v.revokeEnrollmentInTransaction(txCtx, command)
	}, options.Transaction().SetReadConcern(readconcern.Snapshot()))
	if errors.Is(err, domain.ErrEnrollmentConflict) || errors.Is(err, domain.ErrEnrollmentNotFound) {
		return err
	}
	if err != nil {
		return domain.ErrIdentityUnavailable
	}
	return nil
}

func validRevocationTarget(command port.RevokeEnrollmentCommand) bool {
	if _, err := domain.ParseAgentID(command.AgentID); err != nil {
		return false
	}
	for _, value := range []string{command.NodeID, command.ExpectedBindingID} {
		if value == "" || strings.TrimSpace(value) != value {
			return false
		}
	}
	return true
}

// revokeEnrollmentInTransaction requires a caller-owned MongoDB transaction.
// Raw driver errors are preserved so the driver can retry transient conflicts.
func (v *MongoCredentialStore) revokeEnrollmentInTransaction(ctx context.Context, command port.RevokeEnrollmentCommand) error {
	if !validRevocationTarget(command) {
		return domain.ErrEnrollmentConflict
	}
	var anchor credentialRecord
	err := v.collection.FindOne(ctx, bson.M{"_id": command.ExpectedBindingID}).Decode(&anchor)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return domain.ErrEnrollmentNotFound
	}
	if err != nil {
		return err
	}
	if anchor.AgentID != command.AgentID || anchor.Scope != string(domain.ScopeOpAMPConnect) ||
		anchor.EnrollmentID == "" || strings.TrimSpace(anchor.EnrollmentID) != anchor.EnrollmentID {
		return domain.ErrEnrollmentConflict
	}
	var enrollment enrollmentRecord
	err = v.enrollments.FindOne(ctx, bson.M{"_id": anchor.EnrollmentID}).Decode(&enrollment)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return domain.ErrEnrollmentConflict
	}
	if err != nil {
		return err
	}
	if enrollment.AgentID != command.AgentID || enrollment.NodeID != command.NodeID {
		return domain.ErrEnrollmentConflict
	}

	cursor, err := v.collection.Find(ctx, bson.M{"enrollment_id": enrollment.ID}, options.Find().SetLimit(3))
	if err != nil {
		return err
	}
	defer func() { _ = cursor.Close(ctx) }()
	var pair []credentialRecord
	if err := cursor.All(ctx, &pair); err != nil {
		return err
	}
	if len(pair) != 2 {
		return domain.ErrEnrollmentConflict
	}
	var opamp, otlp *credentialRecord
	for i := range pair {
		item := &pair[i]
		if item.AgentID != command.AgentID || item.ID == "" || item.EnrollmentID != enrollment.ID {
			return domain.ErrEnrollmentConflict
		}
		switch item.Scope {
		case string(domain.ScopeOpAMPConnect):
			opamp = item
		case string(domain.ScopeOTLPWrite):
			otlp = item
		default:
			return domain.ErrEnrollmentConflict
		}
	}
	if opamp == nil || otlp == nil || opamp.ID != command.ExpectedBindingID || opamp.ID == otlp.ID {
		return domain.ErrEnrollmentConflict
	}
	if enrollment.Status == string(domain.EnrollmentRevoked) &&
		opamp.Status == string(domain.CredentialRevoked) &&
		otlp.Status == string(domain.CredentialRevoked) {
		return nil
	}
	if enrollment.Status != string(domain.EnrollmentActive) ||
		opamp.Status != string(domain.CredentialActive) ||
		otlp.Status != string(domain.CredentialActive) {
		return domain.ErrEnrollmentConflict
	}

	now := v.now()
	enrollResult, err := v.enrollments.UpdateOne(
		ctx,
		bson.M{"_id": enrollment.ID, "agent_id": command.AgentID, "status": string(domain.EnrollmentActive)},
		bson.M{"$set": bson.M{"status": string(domain.EnrollmentRevoked), "revoked_at": now}},
	)
	if err != nil {
		return err
	}
	if enrollResult.MatchedCount != 1 || enrollResult.ModifiedCount != 1 {
		return domain.ErrEnrollmentConflict
	}
	credResult, err := v.collection.UpdateMany(
		ctx,
		bson.M{
			"_id":           bson.M{"$in": []string{opamp.ID, otlp.ID}},
			"enrollment_id": enrollment.ID,
			"agent_id":      command.AgentID,
			"status":        string(domain.CredentialActive),
		},
		bson.M{"$set": bson.M{"status": string(domain.CredentialRevoked), "revoked_at": now}},
	)
	if err != nil {
		return err
	}
	if credResult.MatchedCount != 2 || credResult.ModifiedCount != 2 {
		return domain.ErrEnrollmentConflict
	}
	return nil
}
