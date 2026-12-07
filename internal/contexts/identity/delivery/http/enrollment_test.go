package http

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"github.com/AR-IMMS/fleet-manager/internal/platform/httpapi"
)

func TestRemovedCoreInternalRestRoutesReturnNotFound(t *testing.T) {
	store := &httpEnrollmentStore{}
	service := enrollmentTestUseCases(store)
	handler, err := NewEnrollmentRoutes(&service)
	if err != nil {
		t.Fatal("create handler", err)
	}
	router := newEnrollmentRouter(handler)
	const testAgentID = "bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5"
	for _, tc := range []struct {
		method, path string
	}{
		{http.MethodPost, "/internal/v1/enrollment/invitations"},
		{http.MethodPost, "/internal/v1/enrollment/invitations/invite-1/cancel"},
		{http.MethodPost, "/internal/v1/nodes/node-1/unlink"},
		{http.MethodPost, "/internal/v1/nodes/node-1/enrollment-gate/close"},
		{http.MethodPut, "/internal/v1/nodes/node-1/enrollment-gate"},
		{http.MethodGet, "/internal/v1/enrollment/operations/op-1"},
		{http.MethodGet, "/internal/v1/installations"},
		{http.MethodGet, "/internal/v1/installations/" + testAgentID},
		{http.MethodGet, "/internal/v1/nodes/node-1/active-installation"},
		{http.MethodPost, "/internal/v1/agents/" + testAgentID + "/revoke"},
		{http.MethodPost, "/internal/v1/enrollment/nodes/node-1/gate"},
	} {
		request := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`))
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != http.StatusNotFound {
			t.Fatalf("%s %s status=%d, want 404 (routes moved to FleetService gRPC and Restate v2)", tc.method, tc.path, response.Code)
		}
	}
}

func TestAgentExchangeReturnsCredentialOnSuccessAndRedactsValidationError(t *testing.T) {
	store := &httpEnrollmentStore{}
	service := enrollmentTestUseCases(store)
	handler, err := NewEnrollmentRoutes(&service)
	if err != nil {
		t.Fatal("create handler", err)
	}
	router := newEnrollmentRouter(handler)

	request := httptest.NewRequest(http.MethodPost, "/v1/enrollment/exchanges", strings.NewReader(`{"enrollment_attempt_id":"attempt-1","agent_id":"bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5","invitation_token":"invitation-secret-012345678901234567890123","recovery_proof":"recovery-secret-01234567890123456789012345"}`)) // gitleaks:allow - synthetic test fixture
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("valid exchange status = %d, body %s", response.Code, response.Body.String())
	}
	var body exchangeResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal("decode response", err)
	}
	if body.Credential != "generated-credential-for-test" || body.CredentialID != "credential-1" {
		t.Fatalf("exchange did not return generated credential: %+v", body)
	}

	secret := "invitation-secret-that-must-not-leak"
	request = httptest.NewRequest(http.MethodPost, "/v1/enrollment/exchanges", strings.NewReader(`{"invitation_token":"`+secret+`"}`))
	request.Header.Set(httpapi.RequestIDHeader, "request-invalid-01")
	response = httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("invalid request status = %d", response.Code)
	}
	if strings.Contains(response.Body.String(), secret) {
		t.Fatal("validation response leaked the submitted invitation secret")
	}
	if response.Header().Get("Content-Type") != "application/problem+json" || response.Header().Get(httpapi.RequestIDHeader) != "request-invalid-01" {
		t.Fatalf("problem response headers = content-type %q request-id %q", response.Header().Get("Content-Type"), response.Header().Get(httpapi.RequestIDHeader))
	}
	var problem httpapi.Problem
	if err := json.Unmarshal(response.Body.Bytes(), &problem); err != nil {
		t.Fatal("decode validation problem", err)
	}
	if problem.Status != http.StatusBadRequest || problem.Code != "INVALID_REQUEST" || problem.RequestID != "request-invalid-01" {
		t.Fatalf("unexpected validation problem: %+v", problem)
	}
}

func TestExpiredInvitationExchangeReturnsGoneProblem(t *testing.T) {
	store := &httpEnrollmentStore{enrollErr: domain.ErrInvitationExpired}
	service := enrollmentTestUseCases(store)
	handler, err := NewEnrollmentRoutes(&service)
	if err != nil {
		t.Fatal("create handler", err)
	}
	request := httptest.NewRequest(http.MethodPost, "/v1/enrollment/exchanges", strings.NewReader(`{"enrollment_attempt_id":"attempt-expired","agent_id":"bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5","invitation_token":"invitation-secret-012345678901234567890123","recovery_proof":"recovery-proof-012345678901234567890123456789"}`)) // gitleaks:allow - synthetic test fixture
	response := httptest.NewRecorder()
	newEnrollmentRouter(handler).ServeHTTP(response, request)
	if response.Code != http.StatusGone {
		t.Fatalf("expired invitation status = %d, body %s", response.Code, response.Body.String())
	}
	var problem httpapi.Problem
	if err := json.Unmarshal(response.Body.Bytes(), &problem); err != nil {
		t.Fatal("decode expired invitation problem", err)
	}
	if problem.Status != http.StatusGone || problem.Code != "INVITATION_REJECTED" || problem.RequestID != response.Header().Get(httpapi.RequestIDHeader) {
		t.Fatalf("expired invitation problem is inconsistent: %+v", problem)
	}
}

func TestEnrollmentRejectsOversizedRequestBody(t *testing.T) {
	store := &httpEnrollmentStore{}
	service := enrollmentTestUseCases(store)
	handler, err := NewEnrollmentRoutes(&service)
	if err != nil {
		t.Fatal("create handler", err)
	}
	secret := strings.Repeat("s", maxEnrollmentRequestBytes+1)
	body := `{"enrollment_attempt_id":"attempt-oversized","agent_id":"bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5","invitation_token":"` + secret + `","recovery_proof":"recovery-proof-012345678901234567890123456789"}`
	request := httptest.NewRequest(http.MethodPost, "/v1/enrollment/exchanges", strings.NewReader(body))
	response := httptest.NewRecorder()
	newEnrollmentRouter(handler).ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("oversized enrollment body status = %d, want %d", response.Code, http.StatusBadRequest)
	}
	if response.Header().Get("Content-Type") != "application/problem+json" {
		t.Fatalf("oversized enrollment content type = %q", response.Header().Get("Content-Type"))
	}
	if strings.Contains(response.Body.String(), secret) {
		t.Fatal("oversized request response leaked the submitted invitation token")
	}
}

func TestAgentExchangeAndRecoveryResponsesMatchWireContract(t *testing.T) {
	store := &httpEnrollmentStore{}
	service := enrollmentTestUseCases(store)
	handler, err := NewEnrollmentRoutes(&service)
	if err != nil {
		t.Fatal("create handler", err)
	}
	router := newEnrollmentRouter(handler)

	request := httptest.NewRequest(http.MethodPost, "/v1/enrollment/exchanges", strings.NewReader(`{"enrollment_attempt_id":"attempt-contract","agent_id":"bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5","invitation_token":"invitation-secret-012345678901234567890123","recovery_proof":"recovery-secret-01234567890123456789012345"}`)) // gitleaks:allow - synthetic test fixture
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusCreated || response.Header().Get("Cache-Control") != "no-store" || response.Header().Get(httpapi.RequestIDHeader) == "" {
		t.Fatalf("exchange response status/cache/request-ID headers = %d/%q/%q", response.Code, response.Header().Get("Cache-Control"), response.Header().Get(httpapi.RequestIDHeader))
	}
	var exchangeBody map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &exchangeBody); err != nil {
		t.Fatal("decode exchange response", err)
	}
	if exchangeBody["credential_scope"] != "opamp.connect" || exchangeBody["credential_expires_at"] != nil {
		t.Fatalf("exchange response does not match proposal: %#v", exchangeBody)
	}

	request = httptest.NewRequest(http.MethodPost, "/v1/enrollment/recoveries", strings.NewReader(`{"enrollment_attempt_id":"attempt-contract","agent_id":"bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5","recovery_proof":"recovery-proof-012345678901234567890123456789"}`))
	response = httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" ||
		response.Header().Get(httpapi.RequestIDHeader) == "" {
		t.Fatalf("recovery response status/cache/request-ID headers = %d/%q/%q", response.Code, response.Header().Get("Cache-Control"), response.Header().Get(httpapi.RequestIDHeader))
	}
	var recoveryBody map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &recoveryBody); err != nil {
		t.Fatal("decode recovery result", err)
	}
	if recoveryBody["credential_scope"] != "opamp.connect" || recoveryBody["credential_expires_at"] != nil {
		t.Fatalf("recovery result does not match exchange result contract: %#v", recoveryBody)
	}
}
