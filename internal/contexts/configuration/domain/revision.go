// Package domain defines immutable configuration revisions and domain invariants.
package domain

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AR-IMMS/fleet-manager/internal/shared/brancherr"
)

// RevisionSource identifies how a configuration revision originated.
type RevisionSource string

const (
	RevisionSourceRawYAML  RevisionSource = "RAW_YAML"
	RevisionSourceComposer RevisionSource = "COMPOSER"
)

// RevisionStatus tracks revision lifecycle state. Only validated revisions are persisted.
type RevisionStatus string

const (
	RevisionStatusValidated RevisionStatus = "VALIDATED"
)

const (
	KindReceiver  = "receiver"
	KindProcessor = "processor"
	KindExporter  = "exporter"
	KindConnector = "connector"
	KindExtension = "extension"
)

const (
	DefaultMaxYAMLBytes = 262144
	MaxNameRunes        = 128
	MaxDescriptionRunes = 256
	MaxActorIDLength    = 128
	MaxDiagnosticsCount = 20
	DefaultListLimit    = 20
	MaxListLimit        = 100
)

var (
	ErrRevisionNotFound         = errors.New("configuration revision not found")
	ErrInvalidConfig            = errors.New("configuration YAML failed validation")
	ErrUnsafePathDetected       = fmt.Errorf("%w: unsafe host filesystem path is forbidden", ErrInvalidConfig)
	ErrInvalidRequest           = errors.New("configuration request is invalid")
	ErrUnsupportedConfmapScheme = errors.New("unsupported OpenTelemetry confmap scheme")
	ErrValidatorUnavailable     = errors.New("configuration validator is unavailable")
	ErrStoreUnavailable         = errors.New("configuration persistence is unavailable")
)

// ErrSecretLiteralDetected rejects plaintext secrets in OTel YAML while pointing
// to ${env:VAR} references. KeyPath identifies the field without echoing values.
func ErrSecretLiteralDetected(keyPath string) error {
	// BRANCH[G02-P04-VaultKMSSecretInjection]
	msg := "plaintext secret literal is forbidden; use ${env:VAR} reference"
	if keyPath != "" {
		msg = fmt.Sprintf("plaintext secret literal is forbidden at %s; use ${env:VAR} reference", keyPath)
	}
	return brancherr.NewSafeFallback(
		"SECRET_LITERAL_REJECTED",
		"BRANCH[G02-P04-VaultKMSSecretInjection]",
		"USE_ENV_VAR_REFERENCE",
		msg,
		ErrInvalidConfig,
	)
}

// ErrRevisionImmutable rejects in-place edits or deletions of existing revisions.
func ErrRevisionImmutable() error {
	// BRANCH[G02-P03-RevisionDiffAndInPlaceEdit]
	return brancherr.NewDeferred(
		"REVISION_IMMUTABLE",
		"BRANCH[G02-P03-RevisionDiffAndInPlaceEdit]",
		"configuration revisions are immutable; create a new revision instead",
	)
}

// ComponentRef identifies a required Collector factory kind and type.
type ComponentRef struct {
	Kind string
	Type string
}

// Revision is an immutable, content-addressed OTel Collector configuration.
type Revision struct {
	RevisionID         string
	ConfigID           string
	Version            uint32
	Name               string
	SHA256             string
	RawYAML            string
	RequiredComponents []ComponentRef
	ReferencedEnvVars  []string
	Source             RevisionSource
	Status             RevisionStatus
	Description        string
	ChangeNote         string
	CreatedBy          string
	CreatedAt          time.Time
}

// Clone returns a copy with independent RequiredComponents and ReferencedEnvVars slices.
func (r Revision) Clone() Revision {
	r.RequiredComponents = slices.Clone(r.RequiredComponents)
	r.ReferencedEnvVars = slices.Clone(r.ReferencedEnvVars)
	return r
}

// NormalizeYAML converts CRLF and bare CR line endings into LF.
func NormalizeYAML(raw string) string {
	if !strings.ContainsRune(raw, '\r') {
		return raw
	}
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	return strings.ReplaceAll(normalized, "\r", "\n")
}

// ComputeSHA256 hashes normalized UTF-8 YAML into 64 lowercase hex characters.
func ComputeSHA256(normalized string) string {
	sum := sha256.Sum256([]byte(normalized))
	return hex.EncodeToString(sum[:])
}

// NewRevisionID generates a canonical lowercase UUIDv4 string using crypto/rand.
func NewRevisionID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate revision ID: %w", err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// ValidateComponentKind checks whether kind is a supported Collector component category.
func ValidateComponentKind(kind string) bool {
	switch kind {
	case KindReceiver, KindProcessor, KindExporter, KindConnector, KindExtension:
		return true
	default:
		return false
	}
}

// CanonicalizeComponents deduplicates and sorts component references by Kind then Type.
func CanonicalizeComponents(items []ComponentRef) []ComponentRef {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[ComponentRef]struct{}, len(items))
	out := make([]ComponentRef, 0, len(items))
	for _, item := range items {
		kind := strings.TrimSpace(item.Kind)
		typ := strings.TrimSpace(item.Type)
		if !ValidateComponentKind(kind) || typ == "" {
			continue
		}
		ref := ComponentRef{Kind: kind, Type: typ}
		if _, ok := seen[ref]; ok {
			continue
		}
		seen[ref] = struct{}{}
		out = append(out, ref)
	}
	slices.SortFunc(out, func(a, b ComponentRef) int {
		if c := strings.Compare(a.Kind, b.Kind); c != 0 {
			return c
		}
		return strings.Compare(a.Type, b.Type)
	})
	return out
}

// NormalizeAndValidateRevisionName trims an optional revision name and validates
// that, when provided, it contains 1..MaxNameRunes valid UTF-8 characters.
func NormalizeAndValidateRevisionName(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !utf8.ValidString(trimmed) || utf8.RuneCountInString(trimmed) > MaxNameRunes {
		return "", fmt.Errorf("%w: name must be between 1 and %d valid UTF-8 characters", ErrInvalidRequest, MaxNameRunes)
	}
	return trimmed, nil
}

// ValidateRawYAMLInput checks UTF-8 validity, non-emptiness, and max byte bounds.
func ValidateRawYAMLInput(raw string, maxBytes int) error {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxYAMLBytes
	}
	if strings.TrimSpace(raw) == "" {
		return fmt.Errorf("%w: raw_yaml is required", ErrInvalidRequest)
	}
	if !utf8.ValidString(raw) {
		return fmt.Errorf("%w: raw_yaml must be valid UTF-8", ErrInvalidRequest)
	}
	if len(raw) > maxBytes {
		return fmt.Errorf("%w: raw_yaml exceeds max size of %d bytes", ErrInvalidRequest, maxBytes)
	}
	return nil
}

// ValidateActorID verifies a safe non-empty actor identifier string.
func ValidateActorID(actorID string) error {
	if actorID == "" || strings.TrimSpace(actorID) != actorID || len(actorID) > MaxActorIDLength {
		return fmt.Errorf("%w: invalid actor ID", ErrInvalidRequest)
	}
	for _, r := range actorID {
		if r < 0x20 || r > 0x7e {
			return fmt.Errorf("%w: actor ID must contain printable ASCII", ErrInvalidRequest)
		}
	}
	return nil
}

// IsValidUUID checks canonical lowercase 8-4-4-4-12 UUID formatting.
func IsValidUUID(id string) bool {
	if len(id) != 36 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
				return false
			}
		}
	}
	return true
}
