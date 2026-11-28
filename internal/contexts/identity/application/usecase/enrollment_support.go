package usecase

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"strings"
	"time"
)

// EnrollmentLifetimes holds the existing deployment lifetime bounds.
// Enrollment, gate, and query operations historically validate these bounds; retaining that
// check avoids changing error behavior during the structural refactor.
type EnrollmentLifetimes struct {
	DefaultInviteTTL time.Duration
	MaximumInviteTTL time.Duration
	RecoveryTTL      time.Duration
}

func (l EnrollmentLifetimes) validate(hasStore bool) error {
	if !hasStore {
		return fmt.Errorf("enrollment store is required")
	}
	if l.DefaultInviteTTL <= 0 || l.MaximumInviteTTL < l.DefaultInviteTTL || l.RecoveryTTL <= 0 {
		return fmt.Errorf("valid invitation and recovery lifetime bounds are required")
	}
	return nil
}

func entropy(reader io.Reader) io.Reader {
	if reader == nil {
		return rand.Reader
	}
	return reader
}

func now(clock func() time.Time) time.Time {
	if clock == nil {
		return time.Now().UTC()
	}
	return clock().UTC()
}

func randomSecret(entropy io.Reader, size int) (string, error) {
	value := make([]byte, size)
	if _, err := io.ReadFull(entropy, value); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(value), nil
}

func digest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func validateEnrollmentInput(value, name string) error {
	if value == "" || strings.TrimSpace(value) != value {
		return fmt.Errorf("enrollment %s is invalid", name)
	}
	return nil
}
