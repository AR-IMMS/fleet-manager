package domain

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/AR-IMMS/fleet-manager/internal/shared/brancherr"
)

func TestNormalizeAndComputeSHA256(t *testing.T) {
	lf := "receivers:\n  otlp:\n"
	crlf := "receivers:\r\n  otlp:\r\n"
	if NormalizeYAML(crlf) != lf {
		t.Fatalf("expected CRLF normalized to LF")
	}
	if ComputeSHA256(NormalizeYAML(crlf)) != ComputeSHA256(lf) {
		t.Fatalf("expected identical SHA-256 across CRLF and LF")
	}
	if got := ComputeSHA256(lf); len(got) != 64 {
		t.Fatalf("expected 64-char hex digest, got %d", len(got))
	}
}

func TestNewRevisionIDFormat(t *testing.T) {
	id1, err := NewRevisionID()
	if err != nil {
		t.Fatalf("NewRevisionID() failed: %v", err)
	}
	id2, err := NewRevisionID()
	if err != nil {
		t.Fatalf("NewRevisionID() failed: %v", err)
	}
	if !IsValidUUID(id1) || !IsValidUUID(id2) || id1 == id2 {
		t.Fatalf("unexpected revision IDs: %q, %q", id1, id2)
	}
}

func TestCanonicalizeComponentsDedupsAndSorts(t *testing.T) {
	got := CanonicalizeComponents([]ComponentRef{
		{Kind: "exporter", Type: "otlphttp"},
		{Kind: "receiver", Type: "otlp"},
		{Kind: "connector", Type: "spanmetrics"},
		{Kind: "exporter", Type: "otlphttp"},
		{Kind: "invalid", Type: "foo"},
	})
	want := []ComponentRef{
		{Kind: "connector", Type: "spanmetrics"},
		{Kind: "exporter", Type: "otlphttp"},
		{Kind: "receiver", Type: "otlp"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestBranchErrorsWrapping(t *testing.T) {
	secErr := ErrSecretLiteralDetected("exporters.otlphttp.headers.authorization")
	if !errors.Is(secErr, ErrInvalidConfig) {
		t.Fatalf("expected secret error to unwrap ErrInvalidConfig")
	}
	var be *brancherr.BranchError
	if !errors.As(secErr, &be) || be.Tag != "BRANCH[G02-P04-VaultKMSSecretInjection]" {
		t.Fatalf("unexpected BranchError: %+v", be)
	}
	if strings.Contains(secErr.Error(), "secret-value") {
		t.Fatalf("unexpected secret leak")
	}

	immErr := ErrRevisionImmutable()
	if !errors.Is(immErr, brancherr.ErrBranchDeferred) {
		t.Fatalf("expected ErrRevisionImmutable to match ErrBranchDeferred")
	}
}
