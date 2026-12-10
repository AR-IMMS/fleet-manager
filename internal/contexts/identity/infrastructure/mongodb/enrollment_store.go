package mongodb

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"fmt"
	"io"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

var errEnrollmentStoreUnavailable = domain.ErrEnrollmentUnavailable

// MongoEnrollmentStore persists recoverable enrollment results as authenticated
// ciphertext. Agent, Enrollment, and Credential writes share a Mongo transaction.
type MongoEnrollmentStore struct {
	database    *mongo.Database
	client      *mongo.Client
	agents      *MongoAgentRepository
	credentials *MongoCredentialStore
	aead        cipher.AEAD
	clock       func() time.Time
	entropy     io.Reader
}

// Compile-time checks keep enrollment, query, and gate ports independent.
var (
	_ port.EnrollmentStore     = (*MongoEnrollmentStore)(nil)
	_ port.EnrollmentReader    = (*MongoEnrollmentStore)(nil)
	_ port.EnrollmentGateStore = (*MongoEnrollmentStore)(nil)
)

// NewMongoEnrollmentStore creates a transactional Mongo adapter. The encryption
// key is a deployment secret and must contain exactly 32 bytes.
func NewMongoEnrollmentStore(database *mongo.Database, encryptionKey []byte) (*MongoEnrollmentStore, error) {
	if database == nil {
		return nil, fmt.Errorf("enrollment database is required")
	}
	if len(encryptionKey) != 32 {
		return nil, fmt.Errorf("enrollment encryption key must be 32 bytes")
	}
	block, err := aes.NewCipher(encryptionKey)
	if err != nil {
		return nil, fmt.Errorf("initialize enrollment encryption: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("initialize enrollment encryption: %w", err)
	}
	agents, err := NewMongoAgentRepository(database)
	if err != nil {
		return nil, err
	}
	credentials, err := NewMongoCredentialStore(database)
	if err != nil {
		return nil, err
	}
	return &MongoEnrollmentStore{
		database:    database,
		client:      database.Client(),
		agents:      agents,
		credentials: credentials,
		aead:        aead,
		clock:       func() time.Time { return time.Now().UTC() },
		entropy:     rand.Reader,
	}, nil
}

// VerifyTransactionSupport fails startup when the Mongo deployment cannot
// provide the atomicity required by enrollment and gate operations.
func (s *MongoEnrollmentStore) VerifyTransactionSupport(ctx context.Context) error {
	session, err := s.client.StartSession()
	if err != nil {
		return errEnrollmentStoreUnavailable
	}
	defer session.EndSession(ctx)
	if _, err := session.WithTransaction(ctx, func(context.Context) (any, error) { return nil, nil }); err != nil {
		return errEnrollmentStoreUnavailable
	}
	return nil
}
