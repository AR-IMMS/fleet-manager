package mongodb

import (
	"encoding/base64"
	"errors"
	"io"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func (s *MongoEnrollmentStore) seal(plaintext, associatedData []byte) (string, error) {
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := io.ReadFull(s.entropy, nonce); err != nil {
		return "", err
	}
	sealed := s.aead.Seal(nonce, nonce, plaintext, associatedData)
	return base64.RawStdEncoding.EncodeToString(sealed), nil
}

func (s *MongoEnrollmentStore) open(value string, associatedData []byte) ([]byte, error) {
	sealed, err := base64.RawStdEncoding.DecodeString(value)
	if err != nil || len(sealed) < s.aead.NonceSize() {
		return nil, errors.New("invalid enrollment ciphertext")
	}
	nonce, ciphertext := sealed[:s.aead.NonceSize()], sealed[s.aead.NonceSize():]
	return s.aead.Open(nil, nonce, ciphertext, associatedData)
}

func (s *MongoEnrollmentStore) openResult(value string, associatedData []byte) (domain.EnrollmentResult, error) {
	plaintext, err := s.open(value, associatedData)
	if err != nil {
		return domain.EnrollmentResult{}, err
	}
	var result domain.EnrollmentResult
	if err := bson.Unmarshal(plaintext, &result); err != nil {
		return domain.EnrollmentResult{}, err
	}
	return result, nil
}
