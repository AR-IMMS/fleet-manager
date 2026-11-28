package mongodb

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"fmt"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"io"
	"time"
)

var errEnrollmentStoreUnavailable = domain.ErrEnrollmentUnavailable

// EnrollmentStore persists recoverable enrollment results as authenticated
// ciphertext. Enrollment and credential insertion share a Mongo transaction.
type EnrollmentStore struct {
	database *mongo.Database
	client   *mongo.Client
	verifier *Verifier
	aead     cipher.AEAD
	clock    func() time.Time
	entropy  io.Reader
}

// NewEnrollmentStore creates a transactional Mongo adapter. The encryption
// key is a deployment secret and must contain exactly 32 bytes.
func NewEnrollmentStore(database *mongo.Database, encryptionKey []byte) (*EnrollmentStore, error) {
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
	verifier, err := NewVerifier(database)
	if err != nil {
		return nil, err
	}
	return &EnrollmentStore{
		database: database,
		client:   database.Client(),
		verifier: verifier,
		aead:     aead,
		clock:    func() time.Time { return time.Now().UTC() },
		entropy:  rand.Reader,
	}, nil
}

// VerifyTransactionSupport fails startup when the Mongo deployment cannot
// provide the atomicity required by enrollment and gate operations.
func (s *EnrollmentStore) VerifyTransactionSupport(ctx context.Context) error {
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
