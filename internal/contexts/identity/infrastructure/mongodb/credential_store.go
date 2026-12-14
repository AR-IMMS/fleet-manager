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
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readconcern"
)

var errInvalidCredentialRecord = errors.New("identity credential record is invalid")

// MongoCredentialStore checks Fleet-issued scoped bearer credentials, verifies
// active Agent and Enrollment trust in snapshot transactions, and atomically owns
// Supervisor instance UID binding.
type MongoCredentialStore struct {
	agents      *mongo.Collection
	enrollments *mongo.Collection
	collection  *mongo.Collection
	client      *mongo.Client
	clock       func() time.Time
}

// Compile-time checks prevent adapter drift from the narrow application ports.
var (
	_ port.IdentityVerifier            = (*MongoCredentialStore)(nil)
	_ port.OTLPVerifier                = (*MongoCredentialStore)(nil)
	_ port.SessionAuthorizer           = (*MongoCredentialStore)(nil)
	_ port.EnrollmentCredentialRevoker = (*MongoCredentialStore)(nil)
)

// NewMongoCredentialStore creates the credential adapter over identity_agents,
// identity_enrollments, and identity_credentials. Call InitializeSchema during
// application startup before accepting requests.
func NewMongoCredentialStore(database *mongo.Database) (*MongoCredentialStore, error) {
	if database == nil {
		return nil, fmt.Errorf("identity database is required")
	}
	return &MongoCredentialStore{
		agents:      database.Collection(agentsCollectionName),
		enrollments: database.Collection(enrollmentsCollectionName),
		collection:  database.Collection(credentialsCollectionName),
		client:      database.Client(),
		clock:       func() time.Time { return time.Now().UTC() },
	}, nil
}

func (v *MongoCredentialStore) now() time.Time {
	if v.clock == nil {
		return time.Now().UTC()
	}
	return v.clock().UTC()
}

func (v *MongoCredentialStore) insertEnrollmentCredential(
	ctx context.Context,
	enrollmentID string,
	agentID domain.AgentID,
	credentialID, credential string,
	scope domain.CredentialScope,
	issuedAt time.Time,
	expiresAt *time.Time,
) error {
	if enrollmentID == "" || strings.TrimSpace(enrollmentID) != enrollmentID ||
		!agentID.Valid() || credentialID == "" || strings.TrimSpace(credentialID) != credentialID ||
		len(credential) < 32 || !scope.Valid() || issuedAt.IsZero() {
		return errInvalidCredentialRecord
	}
	_, err := v.collection.InsertOne(ctx, credentialRecord{
		ID:             credentialID,
		EnrollmentID:   enrollmentID,
		AgentID:        agentID.String(),
		CredentialHash: digest(credential),
		Scope:          string(scope),
		Status:         string(domain.CredentialActive),
		IssuedAt:       issuedAt,
		ExpiresAt:      expiresAt,
	})
	if err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return domain.ErrEnrollmentConflict
		}
		return domain.ErrIdentityUnavailable
	}
	return nil
}

// Verify resolves an active, non-expired opamp.connect credential whose Agent
// and Enrollment generation are active, without retaining or logging the secret.
func (v *MongoCredentialStore) Verify(ctx context.Context, credential string) (domain.Principal, error) {
	if len(credential) < 32 {
		return domain.Principal{}, domain.ErrCredentialRejected
	}
	if ctx == nil || v.client == nil || v.collection == nil || v.enrollments == nil || v.agents == nil {
		return domain.Principal{}, domain.ErrIdentityUnavailable
	}
	session, err := v.client.StartSession()
	if err != nil {
		return domain.Principal{}, domain.ErrIdentityUnavailable
	}
	defer session.EndSession(ctx)

	result, err := session.WithTransaction(ctx, func(txCtx context.Context) (any, error) {
		var found credentialRecord
		err := v.collection.FindOne(txCtx, bson.M{
			"credential_hash": digest(credential),
			"scope":           string(domain.ScopeOpAMPConnect),
			"status":          string(domain.CredentialActive),
		}).Decode(&found)
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, domain.ErrCredentialRejected
		}
		if err != nil {
			return nil, err
		}
		if found.ExpiresAt != nil && !found.ExpiresAt.After(v.now()) {
			return nil, domain.ErrCredentialRejected
		}
		if err := v.verifyActiveTrust(txCtx, found.AgentID, found.EnrollmentID, domain.ErrCredentialRejected); err != nil {
			return nil, err
		}
		principal, principalErr := domain.NewPrincipal(found.AgentID, found.EnrollmentID, found.ID)
		if principalErr != nil {
			return nil, domain.ErrIdentityUnavailable
		}
		return principal, nil
	}, options.Transaction().SetReadConcern(readconcern.Snapshot()))
	if err != nil {
		if errors.Is(err, domain.ErrCredentialRejected) {
			return domain.Principal{}, domain.ErrCredentialRejected
		}
		return domain.Principal{}, domain.ErrIdentityUnavailable
	}
	principal, ok := result.(domain.Principal)
	if !ok {
		return domain.Principal{}, domain.ErrIdentityUnavailable
	}
	return principal, nil
}

// VerifyOTLP accepts only an active, non-expired otlp.write credential whose
// Agent and Enrollment generation are active. It never returns the bearer or digest.
func (v *MongoCredentialStore) VerifyOTLP(ctx context.Context, credential string) (domain.OTLPIdentity, error) {
	if len(credential) < 32 || len(credential) > 256 {
		return domain.OTLPIdentity{}, domain.ErrCredentialRejected
	}
	if ctx == nil || v.client == nil || v.collection == nil || v.enrollments == nil || v.agents == nil {
		return domain.OTLPIdentity{}, domain.ErrIdentityUnavailable
	}
	session, err := v.client.StartSession()
	if err != nil {
		return domain.OTLPIdentity{}, domain.ErrIdentityUnavailable
	}
	defer session.EndSession(ctx)

	result, err := session.WithTransaction(ctx, func(txCtx context.Context) (any, error) {
		var found credentialRecord
		err := v.collection.FindOne(txCtx, bson.M{
			"credential_hash": digest(credential),
			"scope":           string(domain.ScopeOTLPWrite),
			"status":          string(domain.CredentialActive),
		}).Decode(&found)
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, domain.ErrCredentialRejected
		}
		if err != nil {
			return nil, err
		}
		if found.ExpiresAt == nil || !found.ExpiresAt.After(v.now()) {
			return nil, domain.ErrCredentialRejected
		}
		enrollment, trustErr := v.verifyActiveTrustAndLoadEnrollment(txCtx, found.AgentID, found.EnrollmentID, domain.ErrCredentialRejected)
		if trustErr != nil {
			return nil, trustErr
		}
		if _, principalErr := domain.NewPrincipal(found.AgentID, found.EnrollmentID, found.ID); principalErr != nil {
			return nil, domain.ErrIdentityUnavailable
		}
		return domain.OTLPIdentity{
			AgentID:      found.AgentID,
			NodeID:       enrollment.NodeID,
			CredentialID: found.ID,
			Scope:        found.Scope,
			ExpiresAt:    found.ExpiresAt,
		}, nil
	}, options.Transaction().SetReadConcern(readconcern.Snapshot()))
	if err != nil {
		if errors.Is(err, domain.ErrCredentialRejected) {
			return domain.OTLPIdentity{}, domain.ErrCredentialRejected
		}
		return domain.OTLPIdentity{}, domain.ErrIdentityUnavailable
	}
	identity, ok := result.(domain.OTLPIdentity)
	if !ok {
		return domain.OTLPIdentity{}, domain.ErrIdentityUnavailable
	}
	return identity, nil
}

// BindAndAuthorize verifies active Agent/Enrollment/Credential trust and uses a
// conditional update so the first UID is pinned, reconnects require the same UID,
// and revoked or expired trust fails closed.
func (v *MongoCredentialStore) BindAndAuthorize(
	ctx context.Context,
	principal domain.Principal,
	uid []byte,
) error {
	if !principal.Valid() || len(uid) != 16 {
		return domain.ErrSessionUnauthorized
	}
	if ctx == nil || v.client == nil || v.collection == nil || v.enrollments == nil || v.agents == nil {
		return domain.ErrIdentityUnavailable
	}
	uidText := hex.EncodeToString(uid)
	session, err := v.client.StartSession()
	if err != nil {
		return domain.ErrIdentityUnavailable
	}
	defer session.EndSession(ctx)

	_, err = session.WithTransaction(ctx, func(txCtx context.Context) (any, error) {
		if trustErr := v.verifyActiveTrust(txCtx, principal.AgentID().String(), principal.EnrollmentID(), domain.ErrSessionUnauthorized); trustErr != nil {
			return nil, trustErr
		}
		now := v.now()
		filter := bson.M{
			"_id":           principal.CredentialID(),
			"enrollment_id": principal.EnrollmentID(),
			"agent_id":      principal.AgentID().String(),
			"scope":         string(domain.ScopeOpAMPConnect),
			"status":        string(domain.CredentialActive),
			"$and": bson.A{
				bson.M{"$or": bson.A{
					bson.M{"expires_at": bson.M{"$exists": false}},
					bson.M{"expires_at": bson.M{"$gt": now}},
				}},
				bson.M{"$or": bson.A{
					bson.M{"instance_uid": bson.M{"$exists": false}},
					bson.M{"instance_uid": uidText},
				}},
			},
		}
		updateResult, updateErr := v.collection.UpdateOne(txCtx, filter, bson.M{"$set": bson.M{"instance_uid": uidText}})
		if updateErr == nil {
			if updateResult.MatchedCount == 1 {
				return nil, nil
			}
			var current credentialRecord
			lookupErr := v.collection.FindOne(txCtx, bson.M{
				"_id":           principal.CredentialID(),
				"enrollment_id": principal.EnrollmentID(),
				"agent_id":      principal.AgentID().String(),
			}).Decode(&current)
			if errors.Is(lookupErr, mongo.ErrNoDocuments) ||
				current.Status != string(domain.CredentialActive) ||
				current.Scope != string(domain.ScopeOpAMPConnect) ||
				(current.ExpiresAt != nil && !current.ExpiresAt.After(now)) {
				return nil, domain.ErrSessionUnauthorized
			}
			if lookupErr != nil {
				return nil, lookupErr
			}
			if current.InstanceUID != "" && current.InstanceUID != uidText {
				return nil, domain.ErrUIDConflict
			}
			return nil, domain.ErrSessionUnauthorized
		}
		if mongo.IsDuplicateKeyError(updateErr) {
			return nil, domain.ErrUIDConflict
		}
		return nil, updateErr
	}, options.Transaction().SetReadConcern(readconcern.Snapshot()))
	if errors.Is(err, domain.ErrSessionUnauthorized) || errors.Is(err, domain.ErrUIDConflict) {
		return err
	}
	if err != nil {
		return domain.ErrIdentityUnavailable
	}
	return nil
}

func (v *MongoCredentialStore) verifyActiveTrust(ctx context.Context, agentID, enrollmentID string, rejectedErr error) error {
	_, err := v.verifyActiveTrustAndLoadEnrollment(ctx, agentID, enrollmentID, rejectedErr)
	return err
}

func (v *MongoCredentialStore) verifyActiveTrustAndLoadEnrollment(ctx context.Context, agentID, enrollmentID string, rejectedErr error) (enrollmentRecord, error) {
	agentCount, err := v.agents.CountDocuments(ctx, bson.M{"_id": agentID})
	if err != nil {
		return enrollmentRecord{}, err
	}
	if agentCount != 1 {
		return enrollmentRecord{}, rejectedErr
	}
	var enrollment enrollmentRecord
	err = v.enrollments.FindOne(ctx, bson.M{
		"_id":      enrollmentID,
		"agent_id": agentID,
		"status":   string(domain.EnrollmentActive),
	}).Decode(&enrollment)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return enrollmentRecord{}, rejectedErr
	}
	if err != nil {
		return enrollmentRecord{}, err
	}
	return enrollment, nil
}

func digest(credential string) string {
	sum := sha256.Sum256([]byte(credential))
	return hex.EncodeToString(sum[:])
}
