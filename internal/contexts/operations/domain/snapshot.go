// Package domain defines bounded snapshot capture and isolated preview rules.
package domain

import (
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AR-IMMS/fleet-manager/internal/shared/brancherr"
)

const (
	SnapshotCapability   = "io.arimms.snapshot.v1"
	SnapshotRequestType  = "capture_request"
	SnapshotResponseType = "capture_response"

	DefaultSnapshotItems   = 10
	MaxSnapshotItems       = 20
	MaxSnapshotBytes       = 128 * 1024
	DefaultSnapshotTimeout = 5 * time.Second
	MaxSnapshotTimeout     = 10 * time.Second
	MinSnapshotTimeout     = 100 * time.Millisecond

	MaxDraftYAMLBytes = 64 * 1024
	MaxPreviewTimeout = 5 * time.Second
	MaxActorIDLength  = 128
	MaxWarningsCount  = 20
)

var (
	ErrInvalidRequest        = errors.New("operations request is invalid")
	ErrAgentOffline          = errors.New("agent does not have an active OpAMP connection")
	ErrCapabilityUnsupported = errors.New("agent does not support snapshot custom capability")
	ErrSnapshotTimeout       = errors.New("timed out waiting for telemetry snapshot capture")
	ErrSnapshotBusy          = errors.New("too many concurrent snapshot requests in flight for agent")
	ErrInvalidDraftYAML      = errors.New("draft processor YAML failed sandbox validation")
	ErrPreviewFailed         = errors.New("isolated preview execution failed")
	ErrPreviewUnavailable    = errors.New("isolated preview executor is unavailable")
)

// ErrContinuousLiveTapStreaming marks deferred continuous live tap WebSocket streaming.
func ErrContinuousLiveTapStreaming() error {
	// BRANCH[G05-P01-ContinuousLiveTapStreaming]
	return brancherr.NewDeferred(
		"CONTINUOUS_LIVE_TAP_DEFERRED",
		"BRANCH[G05-P01-ContinuousLiveTapStreaming]",
		"continuous live tap streaming is deferred in v0.1; capture bounded snapshots instead",
	)
}

// ErrPersistentSampleReplay marks deferred long-term sample persistence and replay.
func ErrPersistentSampleReplay() error {
	// BRANCH[G05-P01-PersistentSampleReplay]
	return brancherr.NewDeferred(
		"PERSISTENT_SAMPLE_REPLAY_DEFERRED",
		"BRANCH[G05-P01-PersistentSampleReplay]",
		"persistent snapshot sample storage and replay are deferred in v0.1",
	)
}

// ErrStatefulMultiBatchPreview rejects stateful/multi-batch processors in isolated single-batch preview.
func ErrStatefulMultiBatchPreview(detail string) error {
	// BRANCH[G05-P02-StatefulMultiBatchPreview]
	msg := "stateful or multi-batch processors are unsupported in isolated single-batch preview"
	if strings.TrimSpace(detail) != "" {
		msg = fmt.Sprintf("stateful or multi-batch processors are unsupported in isolated preview (%s)", strings.TrimSpace(detail))
	}
	return brancherr.NewSafeFallback(
		"STATEFUL_PREVIEW_UNSUPPORTED",
		"BRANCH[G05-P02-StatefulMultiBatchPreview]",
		"USE_STATELESS_PROCESSOR_ONLY",
		msg,
		ErrInvalidDraftYAML,
	)
}

// ErrFullPipelineSandboxReplay rejects full receiver/exporter/service definitions in processor preview.
func ErrFullPipelineSandboxReplay(detail string) error {
	// BRANCH[G05-P02-FullPipelineSandboxReplay]
	msg := "isolated preview accepts only stateless processors; production exporters and pipeline wiring are forbidden"
	if strings.TrimSpace(detail) != "" {
		msg = fmt.Sprintf("isolated preview accepts only stateless processors (%s)", strings.TrimSpace(detail))
	}
	return brancherr.NewSafeFallback(
		"FULL_PIPELINE_PREVIEW_FORBIDDEN",
		"BRANCH[G05-P02-FullPipelineSandboxReplay]",
		"SUPPLY_PROCESSORS_ONLY",
		msg,
		ErrInvalidDraftYAML,
	)
}

// ValidateSignal verifies supported OpenTelemetry signal categories.
func ValidateSignal(sig string) bool {
	switch sig {
	case "traces", "metrics", "logs":
		return true
	default:
		return false
	}
}

// NewSnapshotID generates a canonical lowercase UUIDv4 correlation ID.
func NewSnapshotID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate snapshot ID: %w", err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// NormalizeYAML converts CRLF/CR into LF.
func NormalizeYAML(raw string) string {
	if !strings.ContainsRune(raw, '\r') {
		return raw
	}
	return strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n")
}

// ValidateDraftYAMLInput enforces UTF-8 and size bounds on draft processor YAML.
func ValidateDraftYAMLInput(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return fmt.Errorf("%w: draft_processor_yaml is required", ErrInvalidRequest)
	}
	if !utf8.ValidString(raw) {
		return fmt.Errorf("%w: draft_processor_yaml must be valid UTF-8", ErrInvalidRequest)
	}
	if len(raw) > MaxDraftYAMLBytes {
		return fmt.Errorf("%w: draft_processor_yaml exceeds max size of %d bytes", ErrInvalidRequest, MaxDraftYAMLBytes)
	}
	return nil
}

// ValidateActorID validates printable ASCII actor identity metadata.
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

// IsValidUUID validates lowercase canonical UUID formatting.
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
