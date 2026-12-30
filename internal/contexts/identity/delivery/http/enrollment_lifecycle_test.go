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
	"github.com/AR-IMMS/fleet-manager/internal/platform/httpapi"
	"github.com/go-chi/chi/v5"
)

func TestEnrollmentRoutesExcludeSupersededCoreInternalEndpoints(t *testing.T) {
	store := &httpEnrollmentStore{}
	service := enrollmentTestUseCases(store)
	handler, err := NewEnrollmentRoutes(&service)
	if err != nil {
		t.Fatal(err)
	}
	router := newEnrollmentRouter(handler)
	for _, path := range []string{
		"/internal/v1/installations",
		"/internal/v1/installations/bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5",
		"/internal/v1/nodes/node-1/active-installation",
		"/internal/v1/enrollment/operations/op-1",
	} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusNotFound {
			t.Fatalf("GET %s status=%d, want 404", path, response.Code)
		}
	}
	// Agent recovery remains mounted over TLS.
	request := httptest.NewRequest(http.MethodPost, "/v1/enrollment/recoveries", strings.NewReader(`{"enrollment_attempt_id":"attempt-1","agent_id":"bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5","recovery_proof":"recovery-secret-01234567890123456789012345"}`)) // gitleaks:allow - synthetic test fixture
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("POST /v1/enrollment/recoveries status=%d body=%s", response.Code, response.Body.String())
	}
	var recovered map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &recovered); err != nil {
		t.Fatal(err)
	}
}

func newEnrollmentRouter(handler *EnrollmentRoutes) chi.Router {
	router := chi.NewRouter()
	router.Use(httpapi.RequestIDMiddleware(nil))
	handler.Mount(router)
	return router
}

func enrollmentTestUseCases(store interface {
	Exchange(context.Context, domain.EnrollmentAttempt) (domain.EnrollmentResult, error)
	Recover(context.Context, string, string, string) (domain.EnrollmentResult, error)
}) EnrollmentUseCases {
	lifetimes := usecase.EnrollmentLifetimes{DefaultInviteTTL: time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: time.Hour}
	return EnrollmentUseCases{
		Exchange: usecase.ExchangeInvitationUseCase{Store: &enrollmentStoreBridge{store}, Lifetimes: lifetimes, OpAMPEndpoint: "wss://fleet.example.test/v1/opamp"},
		Recover:  usecase.RecoverEnrollmentUseCase{Store: &enrollmentStoreBridge{store}, Lifetimes: lifetimes},
	}
}

type enrollmentStoreBridge struct {
	inner interface {
		Exchange(context.Context, domain.EnrollmentAttempt) (domain.EnrollmentResult, error)
		Recover(context.Context, string, string, string) (domain.EnrollmentResult, error)
	}
}

func (b *enrollmentStoreBridge) CreateInvitation(context.Context, domain.EnrollmentInvitation) (domain.EnrollmentInvitation, error) {
	return domain.EnrollmentInvitation{}, nil
}
func (b *enrollmentStoreBridge) CancelInvitation(context.Context, string) (domain.CancelledInvitation, error) {
	return domain.CancelledInvitation{}, nil
}
func (b *enrollmentStoreBridge) Enroll(ctx context.Context, attempt domain.EnrollmentAttempt) (domain.EnrollmentResult, error) {
	return b.inner.Exchange(ctx, attempt)
}
func (b *enrollmentStoreBridge) Recover(ctx context.Context, attemptID, agentID, proof string) (domain.EnrollmentResult, error) {
	return b.inner.Recover(ctx, attemptID, agentID, proof)
}

type httpEnrollmentStore struct {
	enrollErr error
}

func (s *httpEnrollmentStore) Exchange(_ context.Context, attempt domain.EnrollmentAttempt) (domain.EnrollmentResult, error) {
	if s.enrollErr != nil {
		return domain.EnrollmentResult{}, s.enrollErr
	}
	attempt.Result.NodeID = "node-1"
	attempt.Result.CredentialID = "credential-1"
	attempt.Result.Credential = "generated-credential-for-test"
	return attempt.Result, nil
}

func (*httpEnrollmentStore) Recover(context.Context, string, string, string) (domain.EnrollmentResult, error) {
	return domain.EnrollmentResult{AgentID: "bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5", EnrollmentID: "22222222-2222-4222-8222-222222222222", CredentialID: "credential-1", Credential: "generated-credential-for-test", OpAMPEndpoint: "wss://fleet.example.test/v1/opamp"}, nil
}
