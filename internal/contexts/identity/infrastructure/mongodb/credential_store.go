package mongodb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

const collectionName = "identity_installations"

var errRecordNotFound = errors.New("identity record not found")
var errInvalidCredentialRecord = errors.New("identity credential record is invalid")

type record struct {
	AgentID        string     `bson:"agent_id"`
	NodeID         string     `bson:"node_id,omitempty"`
	CredentialID   string     `bson:"credential_id"`
	EnrollmentID   string     `bson:"enrollment_id,omitempty"`
	CredentialHash string     `bson:"credential_hash"`
	Scope          string     `bson:"scope,omitempty"`
	ExpiresAt      *time.Time `bson:"expires_at,omitempty"`
	Status         string     `bson:"status"`
	InstanceUID    string     `bson:"instance_uid,omitempty"`
}

// MongoCredentialStore checks Fleet-issued bearer credentials and atomically owns Supervisor
// instance UID binding. One Mongo document is the concurrency boundary for both.
type MongoCredentialStore struct {
	collection *mongo.Collection
	client     *mongo.Client
}

// Compile-time checks prevent adapter drift from the narrow application ports.
var (
	_ port.IdentityVerifier  = (*MongoCredentialStore)(nil)
	_ port.OTLPVerifier      = (*MongoCredentialStore)(nil)
	_ port.SessionAuthorizer = (*MongoCredentialStore)(nil)
	_ port.CredentialRevoker = (*MongoCredentialStore)(nil)
)

// StoreActiveCredential persists an enrollment-issued token digest and its
// authorized agent mapping. The enrollment result must be returned separately
// to its one-time recipient; raw credentials are never persisted here.
func (v *MongoCredentialStore) StoreActiveCredential(
	ctx context.Context,
	agentID, credentialID, credential string,
) error {
	return v.storeCredentialWithContext(ctx, agentID, credentialID, credential)
}

func (v *MongoCredentialStore) storeCredentialWithContext(
	ctx context.Context,
	agentID, credentialID, credential string,
) error {
	return v.storeCredentialForNode(ctx, agentID, "", credentialID, credential)
}

func (v *MongoCredentialStore) storeCredentialForNode(
	ctx context.Context,
	agentID, nodeID, credentialID, credential string,
) error {
	return v.storeScopedCredentialForNode(ctx, agentID, nodeID, credentialID, credential, "opamp.connect")
}

func (v *MongoCredentialStore) storeScopedCredentialForNode(
	ctx context.Context,
	agentID, nodeID, credentialID, credential, scope string,
) error {
	return v.storeScopedCredentialForNodeWithExpiry(ctx, agentID, nodeID, credentialID, credential, scope, nil)
}

func (v *MongoCredentialStore) storeScopedCredentialForNodeWithExpiry(
	ctx context.Context,
	agentID, nodeID, credentialID, credential, scope string,
	expiresAt *time.Time,
) error {
	return v.insertCredential(ctx, agentID, nodeID, credentialID, credential, scope, "", expiresAt)
}

// storeEnrollmentCredential binds a newly issued credential to its immutable
// enrollment generation. Legacy standalone credentials remain unpaired.
func (v *MongoCredentialStore) storeEnrollmentCredential(
	ctx context.Context,
	agentID, nodeID, credentialID, credential, scope, enrollmentID string,
	expiresAt *time.Time,
) error {
	if enrollmentID == "" || strings.TrimSpace(enrollmentID) != enrollmentID {
		return errInvalidCredentialRecord
	}
	return v.insertCredential(ctx, agentID, nodeID, credentialID, credential, scope, enrollmentID, expiresAt)
}

func (v *MongoCredentialStore) insertCredential(
	ctx context.Context,
	agentID, nodeID, credentialID, credential, scope, enrollmentID string,
	expiresAt *time.Time,
) error {
	principal, err := domain.NewPrincipal(agentID, credentialID)
	if err != nil || credential == "" || len(credential) < 32 || (nodeID != "" && nodeID != strings.TrimSpace(nodeID)) ||
		(scope != "opamp.connect" && scope != "otlp.write") {
		return errInvalidCredentialRecord
	}
	_, err = v.collection.InsertOne(ctx, record{
		AgentID: principal.InstallationID(), NodeID: nodeID, CredentialID: principal.CredentialID(),
		EnrollmentID: enrollmentID, CredentialHash: digest(credential), Scope: scope, ExpiresAt: expiresAt, Status: "ACTIVE",
	})
	if err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return domain.ErrEnrollmentConflict
		}
		return domain.ErrIdentityUnavailable
	}
	return nil
}

// NewMongoCredentialStore creates the credential adapter over the identity collection. Call Migrate and
// EnsureIndexes during application startup before accepting requests.
func NewMongoCredentialStore(database *mongo.Database) (*MongoCredentialStore, error) {
	if database == nil {
		return nil, fmt.Errorf("identity database is required")
	}
	return &MongoCredentialStore{collection: database.Collection(collectionName), client: database.Client()}, nil
}

// Verify resolves an active high-entropy credential without retaining or logging it.
func (v *MongoCredentialStore) Verify(ctx context.Context, credential string) (domain.Principal, error) {
	if len(credential) < 32 {
		return domain.Principal{}, domain.ErrCredentialRejected
	}
	var found record
	err := v.collection.FindOne(ctx, bson.M{
		"credential_hash": digest(credential),
		"status":          "ACTIVE",
		"$or":             opampScopeFilter(),
	}).Decode(&found)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return domain.Principal{}, domain.ErrCredentialRejected
	}
	if err != nil {
		return domain.Principal{}, domain.ErrIdentityUnavailable
	}
	principal, err := domain.NewPrincipal(found.AgentID, found.CredentialID)
	if err != nil {
		return domain.Principal{}, domain.ErrIdentityUnavailable
	}
	return principal, nil
}

func opampScopeFilter() bson.A {
	return bson.A{bson.M{"scope": "opamp.connect"}, bson.M{"scope": bson.M{"$exists": false}}}
}

// VerifyOTLP accepts only an active otlp.write credential. It does not use
// the OpAMP UID binding and never returns the bearer or its digest.
func (v *MongoCredentialStore) VerifyOTLP(ctx context.Context, credential string) (domain.OTLPIdentity, error) {
	if len(credential) < 32 || len(credential) > 256 {
		return domain.OTLPIdentity{}, domain.ErrCredentialRejected
	}
	var found record
	err := v.collection.FindOne(ctx, bson.M{
		"credential_hash": digest(credential), "scope": "otlp.write", "status": "ACTIVE",
	}).Decode(&found)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return domain.OTLPIdentity{}, domain.ErrCredentialRejected
	}
	if err != nil {
		return domain.OTLPIdentity{}, domain.ErrIdentityUnavailable
	}
	if found.ExpiresAt != nil && !found.ExpiresAt.After(time.Now()) {
		return domain.OTLPIdentity{}, domain.ErrCredentialRejected
	}
	if _, err := domain.NewPrincipal(found.AgentID, found.CredentialID); err != nil {
		return domain.OTLPIdentity{}, domain.ErrIdentityUnavailable
	}
	return domain.OTLPIdentity{AgentID: found.AgentID, CredentialID: found.CredentialID, Scope: found.Scope, ExpiresAt: found.ExpiresAt}, nil
}

// BindAndAuthorize uses a conditional single-document update: the first UID is
// pinned, reconnects must present that same UID, and revoked records cannot pass.
func (v *MongoCredentialStore) BindAndAuthorize(
	ctx context.Context,
	principal domain.Principal,
	uid []byte,
) error {
	if !principal.Valid() || len(uid) != 16 {
		return domain.ErrSessionUnauthorized
	}
	uidText := hex.EncodeToString(uid)
	filter := bson.M{
		"agent_id": principal.InstallationID(), "credential_id": principal.CredentialID(),
		"status": "ACTIVE", "scope": bson.M{"$ne": "otlp.write"}, "$or": bson.A{
			bson.M{"instance_uid": bson.M{"$exists": false}},
			bson.M{"instance_uid": uidText},
		},
	}
	result, err := v.collection.UpdateOne(ctx, filter, bson.M{"$set": bson.M{"instance_uid": uidText}})
	if err == nil {
		if result.MatchedCount == 1 {
			return nil
		}
		var current record
		lookupErr := v.collection.FindOne(ctx, bson.M{
			"agent_id": principal.InstallationID(), "credential_id": principal.CredentialID(),
		}).Decode(&current)
		if errors.Is(lookupErr, mongo.ErrNoDocuments) || current.Status != "ACTIVE" {
			return domain.ErrSessionUnauthorized
		}
		if lookupErr != nil {
			return domain.ErrIdentityUnavailable
		}
		if current.InstanceUID != uidText {
			return domain.ErrUIDConflict
		}
		return domain.ErrIdentityUnavailable
	}
	var writeErr mongo.WriteException
	if errors.As(err, &writeErr) {
		for _, item := range writeErr.WriteErrors {
			if item.Code == 11000 {
				return domain.ErrUIDConflict
			}
		}
	}
	return domain.ErrIdentityUnavailable
}

// Revoke atomically fences reconnects and subsequent callback checks.
func (v *MongoCredentialStore) Revoke(ctx context.Context, credentialID string) error {
	result, err := v.collection.UpdateOne(ctx,
		bson.M{"credential_id": credentialID, "status": "ACTIVE"},
		bson.M{"$set": bson.M{"status": "REVOKED"}},
	)
	if err != nil {
		return domain.ErrIdentityUnavailable
	}
	if result.MatchedCount == 0 {
		return errRecordNotFound
	}
	return nil
}

// RevokeAgent commits the OpAMP and OTLP credential fences together.
func (v *MongoCredentialStore) RevokeAgent(ctx context.Context, agentID string) error {
	if strings.TrimSpace(agentID) == "" || strings.TrimSpace(agentID) != agentID {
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
		result, updateErr := v.collection.UpdateMany(txCtx,
			bson.M{"agent_id": agentID, "status": "ACTIVE"}, bson.M{"$set": bson.M{"status": "REVOKED"}})
		if updateErr != nil {
			return nil, updateErr
		}
		if result.MatchedCount > 0 {
			return nil, nil
		}
		count, countErr := v.collection.CountDocuments(txCtx, bson.M{"agent_id": agentID})
		if countErr != nil {
			return nil, countErr
		}
		if count == 0 {
			return nil, domain.ErrEnrollmentNotFound
		}
		return nil, nil
	})
	if errors.Is(err, domain.ErrEnrollmentNotFound) {
		return err
	}
	if err != nil {
		return domain.ErrIdentityUnavailable
	}
	return nil
}

func digest(credential string) string {
	sum := sha256.Sum256([]byte(credential))
	return hex.EncodeToString(sum[:])
}
