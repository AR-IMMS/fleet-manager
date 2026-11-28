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

// RevokeEnrollment commits both credential fences in one transaction. It never
// looks up the current active enrollment by Agent ID: a delayed caller may refer
// to a historical generation even when a replacement is already active.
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

// validRevocationTarget protects direct adapter callers as well as use cases.
func validRevocationTarget(command port.RevokeEnrollmentCommand) bool {
	for _, value := range []string{command.AgentID, command.NodeID, command.ExpectedBindingID} {
		if value == "" || strings.TrimSpace(value) != value {
			return false
		}
	}
	return true
}

// revokeEnrollmentInTransaction requires a caller-owned MongoDB transaction.
// FM06 can reuse this primitive alongside gate ownership and binding release
// without starting a nested transaction. Raw driver errors are intentionally
// preserved here so the driver can retry transient transaction conflicts.
func (v *MongoCredentialStore) revokeEnrollmentInTransaction(ctx context.Context, command port.RevokeEnrollmentCommand) error {
	if !validRevocationTarget(command) {
		return domain.ErrEnrollmentConflict
	}
	var anchor record
	err := v.collection.FindOne(ctx, bson.M{"credential_id": command.ExpectedBindingID}).Decode(&anchor)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return domain.ErrEnrollmentNotFound
	}
	if err != nil {
		return err
	}
	if anchor.AgentID != command.AgentID || anchor.NodeID != command.NodeID || anchor.Scope != "opamp.connect" || anchor.EnrollmentID == "" || strings.TrimSpace(anchor.EnrollmentID) != anchor.EnrollmentID {
		return domain.ErrEnrollmentConflict
	}
	// Read the whole generation, not merely active records. Otherwise a partial
	// revocation or malformed pair could masquerade as an idempotent success.
	cursor, err := v.collection.Find(ctx, bson.M{"enrollment_id": anchor.EnrollmentID}, options.Find().SetLimit(3))
	if err != nil {
		return err
	}
	defer func() { _ = cursor.Close(ctx) }()
	var pair []record
	if err := cursor.All(ctx, &pair); err != nil {
		return err
	}
	if len(pair) != 2 {
		return domain.ErrEnrollmentConflict
	}
	var opamp, otlp *record
	for i := range pair {
		item := &pair[i]
		if item.AgentID != command.AgentID || item.CredentialID == "" || item.EnrollmentID != anchor.EnrollmentID {
			return domain.ErrEnrollmentConflict
		}
		switch item.Scope {
		case "opamp.connect":
			opamp = item
		case "otlp.write":
			otlp = item
		default:
			return domain.ErrEnrollmentConflict
		}
	}
	if opamp == nil || otlp == nil || opamp.CredentialID != command.ExpectedBindingID || opamp.NodeID != command.NodeID || otlp.NodeID != "" || opamp.CredentialID == otlp.CredentialID {
		return domain.ErrEnrollmentConflict
	}
	// Mixed states require explicit reconciliation, not an implicit repair.
	if opamp.Status == "REVOKED" && otlp.Status == "REVOKED" {
		return nil
	}
	if opamp.Status != "ACTIVE" || otlp.Status != "ACTIVE" {
		return domain.ErrEnrollmentConflict
	}
	// Expiry does not prevent revocation. The write is fenced by exact IDs and
	// generation, and the transaction rolls back unless both records transition.
	result, err := v.collection.UpdateMany(ctx, bson.M{
		"credential_id": bson.M{"$in": []string{opamp.CredentialID, otlp.CredentialID}},
		"enrollment_id": anchor.EnrollmentID, "agent_id": command.AgentID, "status": "ACTIVE",
	}, bson.M{"$set": bson.M{"status": "REVOKED"}})
	if err != nil {
		return err
	}
	if result.MatchedCount != 2 || result.ModifiedCount != 2 {
		return domain.ErrEnrollmentConflict
	}
	return nil
}
