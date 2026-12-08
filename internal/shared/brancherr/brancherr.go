// Package brancherr defines standardized deferred-branch and safe-fallback errors.
package brancherr

import (
	"errors"
	"fmt"
	"regexp"
)

// ErrBranchDeferred is the sentinel error matched via errors.Is for deferred
// non-trunk capabilities.
var ErrBranchDeferred = errors.New("branch capability deferred")

var (
	tagPattern    = regexp.MustCompile(`^BRANCH\[[A-Za-z0-9-]+\]$`)
	reasonPattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,61}[A-Z0-9]$`)
)

// Kind classifies how delivery adapters translate a BranchError.
type Kind string

const (
	// KindDeferred maps to gRPC Unimplemented (HTTP 501).
	KindDeferred Kind = "DEFERRED"
	// KindSafeFallback maps to gRPC FailedPrecondition (HTTP 409).
	KindSafeFallback Kind = "SAFE_FALLBACK"
)

// BranchError carries a traceable BRANCH[Goal-Problem-Name] tag and safe fallback
// guidance without leaking sensitive runtime values.
type BranchError struct {
	Kind     Kind
	Reason   string
	Tag      string
	Fallback string
	Message  string
	Cause    error
}

// NewDeferred constructs a BranchError for a deferred capability outside the trunk.
func NewDeferred(reason, tag, message string) *BranchError {
	return normalize(&BranchError{
		Kind:    KindDeferred,
		Reason:  reason,
		Tag:     tag,
		Message: message,
	})
}

// NewSafeFallback constructs a BranchError for a guarded fail-safe rejection.
func NewSafeFallback(reason, tag, fallback, message string, cause error) *BranchError {
	return normalize(&BranchError{
		Kind:     KindSafeFallback,
		Reason:   reason,
		Tag:      tag,
		Fallback: fallback,
		Message:  message,
		Cause:    cause,
	})
}

func normalize(be *BranchError) *BranchError {
	if !reasonPattern.MatchString(be.Reason) {
		be.Reason = "BRANCH_CAPABILITY_DEFERRED"
	}
	if !tagPattern.MatchString(be.Tag) {
		be.Tag = "BRANCH[UNSPECIFIED]"
	}
	if be.Message == "" {
		be.Message = "requested capability is unavailable on trunk"
	}
	return be
}

// Validate checks that the BranchError carries valid Kind, AIP-193 Reason, and Tag.
func (e *BranchError) Validate() error {
	if e == nil {
		return errors.New("branch error is nil")
	}
	if e.Kind != KindDeferred && e.Kind != KindSafeFallback {
		return fmt.Errorf("invalid branch error kind %q", e.Kind)
	}
	if !reasonPattern.MatchString(e.Reason) {
		return fmt.Errorf("invalid AIP-193 error reason %q", e.Reason)
	}
	if !tagPattern.MatchString(e.Tag) {
		return fmt.Errorf("invalid branch tag %q", e.Tag)
	}
	if e.Message == "" {
		return errors.New("branch error message is required")
	}
	return nil
}

// Error formats a concise diagnostic string preserving the BRANCH tag.
func (e *BranchError) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Fallback != "" {
		return fmt.Sprintf("%s (%s; fallback=%s)", e.Message, e.Tag, e.Fallback)
	}
	return fmt.Sprintf("%s (%s)", e.Message, e.Tag)
}

// Unwrap returns the wrapped domain or sentinel cause, if any.
func (e *BranchError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// Is allows errors.Is(err, ErrBranchDeferred) for deferred branches and matching
// by Tag when target is another *BranchError.
func (e *BranchError) Is(target error) bool {
	if e == nil {
		return false
	}
	if target == ErrBranchDeferred {
		return e.Kind == KindDeferred
	}
	other, ok := target.(*BranchError)
	if !ok || other == nil {
		return false
	}
	return e.Tag == other.Tag && e.Kind == other.Kind
}
