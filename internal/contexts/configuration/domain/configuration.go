package domain

import (
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AR-IMMS/fleet-manager/internal/shared/brancherr"
)

const (
	MaxChangeNoteRunes     = 256
	MaxSearchQueryRunes    = 128
	DefaultConfigListLimit = 20
	MaxConfigListLimit     = 100
	ConfigPlatformLinux    = PlatformLinux
	ConfigPlatformWindows  = PlatformWindows
)

var (
	ErrConfigurationNotFound         = errors.New("configuration not found")
	ErrConfigurationNameConflict     = errors.New("configuration name already exists")
	ErrPlatformComponentIncompatible = fmt.Errorf("%w: component is incompatible with configuration platform", ErrInvalidConfig)
)

// Configuration is the logical 2-tier parent entity owning numbered immutable Revisions.
type Configuration struct {
	ConfigID                 string
	Name                     string
	NameNormalized           string
	Description              string
	Platform                 string
	LatestVersion            uint32
	LatestRevisionID         string
	LatestRevisionSHA256     string
	LatestSource             RevisionSource
	LatestRequiredComponents []ComponentRef
	CreatedBy                string
	CreatedAt                time.Time
	UpdatedAt                time.Time
}

// Clone returns a copy with independent LatestRequiredComponents slice.
func (c Configuration) Clone() Configuration {
	c.LatestRequiredComponents = slices.Clone(c.LatestRequiredComponents)
	return c
}

// NewConfigID generates a canonical lowercase UUIDv4 string using crypto/rand.
func NewConfigID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate config ID: %w", err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// NormalizeConfigurationName trims a required configuration name, verifies length
// bounds (1..MaxNameRunes UTF-8 runes), and returns both display and lowercase key.
func NormalizeConfigurationName(raw string) (name string, normalized string, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !utf8.ValidString(trimmed) || utf8.RuneCountInString(trimmed) > MaxNameRunes {
		return "", "", fmt.Errorf("%w: name must be between 1 and %d valid UTF-8 characters", ErrInvalidRequest, MaxNameRunes)
	}
	return trimmed, strings.ToLower(trimmed), nil
}

// NormalizeConfigurationDescription trims an optional configuration description
// and validates UTF-8 and max rune length.
func NormalizeConfigurationDescription(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if !utf8.ValidString(trimmed) || utf8.RuneCountInString(trimmed) > MaxDescriptionRunes {
		return "", fmt.Errorf("%w: description exceeds %d characters or is invalid UTF-8", ErrInvalidRequest, MaxDescriptionRunes)
	}
	return trimmed, nil
}

// NormalizeChangeNote trims an optional revision change_note and validates UTF-8
// and max rune length.
func NormalizeChangeNote(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if !utf8.ValidString(trimmed) || utf8.RuneCountInString(trimmed) > MaxChangeNoteRunes {
		return "", fmt.Errorf("%w: change_note exceeds %d characters or is invalid UTF-8", ErrInvalidRequest, MaxChangeNoteRunes)
	}
	return trimmed, nil
}

// NormalizeAndValidatePlatform trims, lowercases, and validates configuration platform.
func NormalizeAndValidatePlatform(raw string) (string, error) {
	p := strings.ToLower(strings.TrimSpace(raw))
	if !ValidatePlatform(p) {
		return "", fmt.Errorf("%w: platform must be linux or windows", ErrInvalidRequest)
	}
	return p, nil
}

// ErrPlatformMismatch builds a structured invalid-config error detailing which
// component is incompatible with the target configuration platform.
func ErrPlatformMismatch(platform string, ref ComponentRef, supported []string) error {
	return brancherr.NewSafeFallback(
		"PLATFORM_COMPONENT_INCOMPATIBLE",
		"BRANCH[G03-P03-PlatformComponentValidation]",
		"USE_COMPATIBLE_COMPONENT",
		fmt.Sprintf("component %s/%s supports platforms [%s], incompatible with configuration platform %q",
			ref.Kind, ref.Type, strings.Join(supported, ", "), platform),
		ErrPlatformComponentIncompatible,
	)
}

// ValidateComponentPlatforms cross-checks every component referenced in a revision
// against catalog platform constraints. Components absent from the catalog or with
// empty Platforms are treated as cross-platform.
func ValidateComponentPlatforms(
	platform string,
	components []ComponentRef,
	lookup func(kind, typ string) (CatalogComponent, bool),
) error {
	if lookup == nil || len(components) == 0 {
		return nil
	}
	for _, ref := range components {
		spec, ok := lookup(ref.Kind, ref.Type)
		if !ok || len(spec.Platforms) == 0 {
			continue
		}
		if !slices.Contains(spec.Platforms, platform) {
			return ErrPlatformMismatch(platform, ref, spec.Platforms)
		}
	}
	return nil
}

// InferPlatformFromComponents guesses platform for legacy backfill/bridge configs:
// returns "windows" when a windows-specific component or name hint is present,
// otherwise defaults to "linux".
func InferPlatformFromComponents(components []ComponentRef, name string) string {
	for _, ref := range components {
		t := strings.ToLower(strings.TrimSpace(ref.Type))
		if t == "windows_event_log" || strings.HasPrefix(t, "windows") {
			return ConfigPlatformWindows
		}
	}
	lowerName := strings.ToLower(strings.TrimSpace(name))
	if strings.Contains(lowerName, "windows") || strings.HasPrefix(lowerName, "win-") || strings.Contains(lowerName, "-win-") || strings.HasSuffix(lowerName, "-win") {
		return ConfigPlatformWindows
	}
	return ConfigPlatformLinux
}
