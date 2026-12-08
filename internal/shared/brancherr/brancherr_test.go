package brancherr

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestDeferredMatchesSentinelAndValidates(t *testing.T) {
	err := NewDeferred("REVISION_IMMUTABLE", "BRANCH[G02-P03-RevisionDiffAndInPlaceEdit]", "config revisions are immutable")
	if err := err.Validate(); err != nil {
		t.Fatalf("Validate() unexpected error: %v", err)
	}
	if !errors.Is(err, ErrBranchDeferred) {
		t.Fatalf("expected errors.Is(err, ErrBranchDeferred) = true")
	}
	wrapped := fmt.Errorf("rpc failed: %w", err)
	if !errors.Is(wrapped, ErrBranchDeferred) {
		t.Fatalf("expected wrapped deferred error to match ErrBranchDeferred")
	}
	var got *BranchError
	if !errors.As(wrapped, &got) || got.Tag != "BRANCH[G02-P03-RevisionDiffAndInPlaceEdit]" {
		t.Fatalf("expected errors.As to extract tag, got %+v", got)
	}
	if !strings.Contains(err.Error(), "BRANCH[G02-P03-RevisionDiffAndInPlaceEdit]") {
		t.Fatalf("Error() missing tag: %q", err.Error())
	}
}

func TestSafeFallbackDoesNotMatchDeferredAndUnwrapsCause(t *testing.T) {
	cause := errors.New("literal detected")
	err := NewSafeFallback(
		"SECRET_LITERAL_REJECTED",
		"BRANCH[G02-P04-VaultKMSSecretInjection]",
		"USE_ENV_VAR_REFERENCE",
		"plaintext secret is not allowed",
		cause,
	)
	if err := err.Validate(); err != nil {
		t.Fatalf("Validate() unexpected error: %v", err)
	}
	if errors.Is(err, ErrBranchDeferred) {
		t.Fatalf("safe fallback should not match ErrBranchDeferred")
	}
	if !errors.Is(err, cause) {
		t.Fatalf("expected Unwrap() to match cause")
	}
	sameTag := NewSafeFallback("OTHER", "BRANCH[G02-P04-VaultKMSSecretInjection]", "", "other", nil)
	if !errors.Is(err, sameTag) {
		t.Fatalf("expected same Kind+Tag BranchError to match")
	}
}

func TestNormalizeRejectsMalformedTagOrReason(t *testing.T) {
	err := NewDeferred("bad-reason", "bad tag!", "")
	if err.Reason != "BRANCH_CAPABILITY_DEFERRED" {
		t.Fatalf("unexpected fallback reason %q", err.Reason)
	}
	if err.Tag != "BRANCH[UNSPECIFIED]" {
		t.Fatalf("unexpected fallback tag %q", err.Tag)
	}
	if err.Message == "" {
		t.Fatalf("expected non-empty fallback message")
	}
}
