package domain

import (
	"errors"
	"testing"
	"time"
)

func TestParseAgentID(t *testing.T) {
	t.Parallel()

	valid := "bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5"
	parsed, err := ParseAgentID(valid)
	if err != nil {
		t.Fatalf("ParseAgentID(%q) error = %v", valid, err)
	}
	if parsed.String() != valid || !parsed.Valid() {
		t.Fatalf("unexpected parsed AgentID: %q valid=%v", parsed.String(), parsed.Valid())
	}

	invalid := []string{
		"",
		" ",
		"agent-1",
		"BFBFE8C8-2BF5-4B77-86B0-29071C9CA1E5", // uppercase rejected without normalization
		" bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5",
		"bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5 ",
		"bfbfe8c82bf54b7786b029071c9ca1e5",
		"bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5-extra",
		"bfbfe8c8-2bf5-4b77-86b0-29071c9ca1eg",
	}
	for _, raw := range invalid {
		t.Run(raw, func(t *testing.T) {
			t.Parallel()
			if _, err := ParseAgentID(raw); !errors.Is(err, ErrInvalidAgentID) {
				t.Fatalf("ParseAgentID(%q) error = %v, want ErrInvalidAgentID", raw, err)
			}
			if AgentID(raw).Valid() {
				t.Fatalf("AgentID(%q).Valid() = true, want false", raw)
			}
		})
	}
}

func TestAgentAndCredentialValidation(t *testing.T) {
	t.Parallel()

	id := AgentID("bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5")
	now := time.Now().UTC()
	if err := (Agent{ID: id, RegisteredAt: now}).Validate(); err != nil {
		t.Fatalf("valid Agent rejected: %v", err)
	}
	if err := (Agent{ID: "not-a-uuid", RegisteredAt: now}).Validate(); !errors.Is(err, ErrEnrollmentConflict) {
		t.Fatalf("invalid Agent ID error = %v", err)
	}
	if err := (Agent{ID: id}).Validate(); !errors.Is(err, ErrEnrollmentConflict) {
		t.Fatalf("zero timestamp Agent error = %v", err)
	}

	cred := Credential{
		ID:           "cred-1",
		EnrollmentID: "enroll-1",
		AgentID:      id,
		Scope:        ScopeOpAMPConnect,
		Status:       CredentialActive,
		IssuedAt:     now,
	}
	if err := cred.Validate(); err != nil {
		t.Fatalf("valid Credential rejected: %v", err)
	}
	otlpWithUID := Credential{
		ID:           "cred-2",
		EnrollmentID: "enroll-1",
		AgentID:      id,
		Scope:        ScopeOTLPWrite,
		Status:       CredentialActive,
		IssuedAt:     now,
		InstanceUID:  "0123456789abcdef0123456789abcdef",
	}
	if err := otlpWithUID.Validate(); !errors.Is(err, ErrEnrollmentConflict) {
		t.Fatalf("OTLP credential with instance_uid error = %v", err)
	}
}
