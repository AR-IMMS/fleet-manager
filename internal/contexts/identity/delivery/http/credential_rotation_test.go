package http

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"github.com/go-chi/chi/v5"
)

type stubOpAMPVerifier struct {
	principal domain.Principal
	err       error
}

func (s stubOpAMPVerifier) Verify(context.Context, string) (domain.Principal, error) {
	return s.principal, s.err
}

type stubOTLPRotator struct {
	lastAgentID      string
	lastEnrollmentID string
	lastCredID       string
	lastToken        string
	err              error
}

func (s *stubOTLPRotator) RotateOTLPCredential(_ context.Context, agentID domain.AgentID, enrollmentID, credentialID, token string, _, _ time.Time) error {
	s.lastAgentID = agentID.String()
	s.lastEnrollmentID = enrollmentID
	s.lastCredID = credentialID
	s.lastToken = token
	return s.err
}

func TestCredentialRotationRouteAuthAndSuccess(t *testing.T) {
	agentID := "bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5"
	parsedID, _ := domain.ParseAgentID(agentID)
	principal, _ := domain.NewPrincipal(parsedID.String(), "enroll-1", "cred-opamp-1")
	rotator := &stubOTLPRotator{}

	var rotatedAgentID string
	routes, err := NewEnrollmentRoutes(&EnrollmentUseCases{
		RotateOTLP: &usecase.RotateOTLPCredentialUseCase{
			Verifier:  stubOpAMPVerifier{principal: principal},
			Rotator:   rotator,
			OnRotated: func(_ context.Context, id string) { rotatedAgentID = id },
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	routes.Mount(r)

	// Missing bearer fails 401.
	req := httptest.NewRequest(http.MethodPost, "/v1/credentials/rotate", strings.NewReader(`{"agent_id":"`+agentID+`"}`))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without bearer, got %d", rec.Code)
	}

	// Mismatched agent_id fails 401.
	req = httptest.NewRequest(http.MethodPost, "/v1/credentials/rotate", strings.NewReader(`{"agent_id":"11111111-2222-4333-8444-555555555555"}`))
	req.Header.Set("Authorization", "Bearer opamp-secret-012345678901234567890123456789")
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on agent_id mismatch, got %d", rec.Code)
	}

	// Valid request rotates OTLP token and returns Cache-Control: no-store.
	req = httptest.NewRequest(http.MethodPost, "/v1/credentials/rotate", strings.NewReader(`{"agent_id":"`+agentID+`"}`))
	req.Header.Set("Authorization", "Bearer opamp-secret-012345678901234567890123456789")
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on valid rotation, got %d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected Cache-Control: no-store, got %q", rec.Header().Get("Cache-Control"))
	}
	var resp rotateOTLPResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.SchemaVersion != 1 || resp.Scope != "otlp.write" || resp.Token != rotator.lastToken || resp.ExpiresAt == nil {
		t.Fatalf("unexpected rotate response: %+v", resp)
	}
	if rotatedAgentID != agentID {
		t.Fatalf("expected OnRotated(%q), got %q", agentID, rotatedAgentID)
	}
}
