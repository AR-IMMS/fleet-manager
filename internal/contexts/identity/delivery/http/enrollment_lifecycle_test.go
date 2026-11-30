package http

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"github.com/AR-IMMS/fleet-manager/internal/platform/httpapi"
	"github.com/go-chi/chi/v5"
)

func TestCoreInstallationLookupsRequireVerifiedCertificateAndNeverReturnSecrets(t *testing.T) {
	store := &httpEnrollmentStore{}
	service := enrollmentTestUseCases(store)
	handler, err := NewEnrollmentRoutes(&service, "fleet-core")
	if err != nil {
		t.Fatal("create handler", err)
	}
	router := newEnrollmentRouter(handler)

	for _, path := range []string{
		"/internal/v1/installations/agent-1",
		"/internal/v1/nodes/node-1/active-installation",
	} {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated lookup %s status = %d", path, response.Code)
		}
	}

	request := httptest.NewRequest(http.MethodGet, "/internal/v1/installations/agent-1", nil)
	certificate := &x509.Certificate{Subject: pkix.Name{CommonName: "fleet-core"}}
	request.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{certificate}, VerifiedChains: [][]*x509.Certificate{{certificate}}}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("authenticated installation lookup status = %d: %s", response.Code, response.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal("decode installation response", err)
	}
	if body["installation_id"] != "agent-1" || body["node_id"] != "node-1" || body["status"] != "ACTIVE" || body["credential_id"] != "generation-1" {
		t.Fatalf("unexpected installation response: %#v", body)
	}
	for _, secret := range []string{"credential", "credential_hash", "invitation_token"} {
		if _, exists := body[secret]; exists {
			t.Fatalf("installation response leaked %q: %#v", secret, body)
		}
	}

	request = httptest.NewRequest(http.MethodGet, "/internal/v1/nodes/node-1/active-installation", nil)
	request.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{certificate}, VerifiedChains: [][]*x509.Certificate{{certificate}}}
	response = httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"installation_id":"agent-1"`) || !strings.Contains(response.Body.String(), `"credential_id":"generation-1"`) {
		t.Fatalf("active installation by Node response = %d: %s", response.Code, response.Body.String())
	}

	request = httptest.NewRequest(http.MethodGet, "/internal/v1/enrollment/operations/op-1", nil)
	request.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{certificate}, VerifiedChains: [][]*x509.Certificate{{certificate}}}
	response = httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"schema_version":1`) ||
		!strings.Contains(response.Body.String(), `"invitation_id":"inv-1"`) || !strings.Contains(response.Body.String(), `"status":"EXCHANGED"`) {
		t.Fatalf("operation status does not match proposal: %d %s", response.Code, response.Body.String())
	}
}

func TestCoreLifecycleRoutesSupportCancellationGateCompensationAndRejectLegacyRevocation(t *testing.T) {
	store := &httpEnrollmentStore{}
	service := enrollmentTestUseCases(store)
	handler, err := NewEnrollmentRoutes(&service, "fleet-core")
	if err != nil {
		t.Fatal(err)
	}
	router := newEnrollmentRouter(handler)
	certificate := &x509.Certificate{Subject: pkix.Name{CommonName: "fleet-core"}}
	newRequest := func(method, path, body string) *http.Request {
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{certificate}, VerifiedChains: [][]*x509.Certificate{{certificate}}}
		request.Header.Set("X-ARIMMS-Operation-Id", "lifecycle-op-1")
		return request
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, newRequest(http.MethodPost, "/internal/v1/enrollment/invitations/invite-1/cancel", "{\"schema_version\":1,\"operation_id\":\"lifecycle-op-1\"}"))
	if response.Code != http.StatusNoContent || store.cancelledID != "invite-1" {
		t.Fatalf("cancel response=%d cancelled=%q", response.Code, store.cancelledID)
	}

	response = httptest.NewRecorder()
	router.ServeHTTP(response, newRequest(http.MethodPost, "/internal/v1/nodes/node-1/enrollment-gate/close", ""))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "\"previous_state\":\"OPEN\"") || !strings.Contains(response.Body.String(), "\"binding_id\":\"credential-1\"") {
		t.Fatalf("gate close response=%d body=%s", response.Code, response.Body.String())
	}

	response = httptest.NewRecorder()
	router.ServeHTTP(response, newRequest(http.MethodPut, "/internal/v1/nodes/node-1/enrollment-gate", "{\"schema_version\":1,\"operation_id\":\"lifecycle-op-1\",\"version\":1,\"state\":\"OPEN\"}"))
	if response.Code != http.StatusNoContent {
		t.Fatalf("gate compensation response=%d body=%s", response.Code, response.Body.String())
	}

	response = httptest.NewRecorder()
	router.ServeHTTP(response, newRequest(http.MethodPost, "/internal/v1/agents/agent-1/revoke", ""))
	if response.Code != http.StatusNotFound || store.revokedID != "" {
		t.Fatalf("revoke response=%d revoked=%q", response.Code, store.revokedID)
	}
}

func newEnrollmentRouter(handler *EnrollmentRoutes) chi.Router {
	router := chi.NewRouter()
	router.Use(httpapi.RequestIDMiddleware(nil))
	handler.Mount(router)
	return router
}

func enrollmentTestUseCases(store interface {
	port.EnrollmentStore
	port.EnrollmentReader
	port.EnrollmentGateStore
}) EnrollmentUseCases {
	unlinker, _ := store.(port.UnlinkStore)
	lifetimes := usecase.EnrollmentLifetimes{DefaultInviteTTL: time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: time.Hour}
	return EnrollmentUseCases{
		Create:   usecase.CreateInvitationUseCase{Store: store, Lifetimes: lifetimes},
		Cancel:   usecase.CancelInvitationUseCase{Store: store, Lifetimes: lifetimes},
		Exchange: usecase.ExchangeInvitationUseCase{Store: store, Lifetimes: lifetimes, OpAMPEndpoint: "wss://fleet.example.test/v1/opamp"},
		Recover:  usecase.RecoverEnrollmentUseCase{Store: store, Lifetimes: lifetimes},
		Gate:     usecase.ManageEnrollmentGateUseCase{Store: store, Lifetimes: lifetimes},
		Queries:  usecase.QueryEnrollmentUseCase{Reader: store, Lifetimes: lifetimes},
		Unlink:   usecase.UnlinkInstallationUseCase{Store: unlinker},
	}
}

type httpEnrollmentStore struct {
	createCalls         int
	lastActor           string
	lastIdempotencyHash string
	invitations         map[string]domain.EnrollmentInvitation
	enrollErr           error
	cancelledID         string
	revokedID           string
}

func (s *httpEnrollmentStore) CancelInvitation(_ context.Context, id, _ string) error {
	s.cancelledID = id
	return nil
}
func (s *httpEnrollmentStore) RevokeAgent(_ context.Context, id string) error {
	s.revokedID = id
	return nil
}

func (s *httpEnrollmentStore) CreateInvitation(_ context.Context, invitation domain.EnrollmentInvitation) (domain.EnrollmentInvitation, error) {
	s.createCalls++
	s.lastActor = invitation.ActorID
	s.lastIdempotencyHash = invitation.IdempotencyHash
	if s.invitations == nil {
		s.invitations = make(map[string]domain.EnrollmentInvitation)
	}
	if current, ok := s.invitations[invitation.IdempotencyHash]; ok {
		if current.OperationID != invitation.OperationID || current.Fingerprint != invitation.Fingerprint {
			return domain.EnrollmentInvitation{}, domain.ErrEnrollmentConflict
		}
		current.Replayed = true
		return current, nil
	}
	s.invitations[invitation.IdempotencyHash] = invitation
	return invitation, nil
}

func (s *httpEnrollmentStore) Enroll(_ context.Context, attempt domain.EnrollmentAttempt) (domain.EnrollmentResult, error) {
	if s.enrollErr != nil {
		return domain.EnrollmentResult{}, s.enrollErr
	}
	attempt.Result.NodeID = "node-1"
	attempt.Result.CredentialID = "credential-1"
	attempt.Result.Credential = "generated-credential-for-test"
	return attempt.Result, nil
}

func (*httpEnrollmentStore) Recover(context.Context, string, string, string) (domain.EnrollmentResult, error) {
	return domain.EnrollmentResult{AgentID: "agent-1", CredentialID: "credential-1", Credential: "generated-credential-for-test", OpAMPEndpoint: "wss://fleet.example.test/v1/opamp"}, nil
}

func (*httpEnrollmentStore) CloseGate(_ context.Context, nodeID, operationID string) (port.EnrollmentGateTransition, error) {
	return port.EnrollmentGateTransition{NodeID: nodeID, OperationID: operationID, Version: 1, PreviousState: domain.EnrollmentGateOpen, ActiveInstallationID: "agent-1", ActiveBindingID: "credential-1"}, nil
}
func (*httpEnrollmentStore) CompleteGate(context.Context, string, string, int64, domain.EnrollmentGateStatus) error {
	return nil
}

func (*httpEnrollmentStore) ChangeGate(_ context.Context, command port.ChangeEnrollmentGateCommand) (domain.EnrollmentGate, error) {
	return domain.EnrollmentGate{NodeID: command.NodeID, Status: command.Status, OperationID: command.OperationID, Version: 1}, nil
}

func (*httpEnrollmentStore) GetStatus(_ context.Context, operationID string) (domain.EnrollmentStatus, error) {
	return domain.EnrollmentStatus{OperationID: operationID, InvitationID: "inv-1", NodeID: "node-1", Status: "EXCHANGED", AgentID: "agent-1", CredentialID: "credential-1"}, nil
}

func (*httpEnrollmentStore) GetInstallationByAgentID(_ context.Context, agentID string) (domain.EnrollmentInstallation, error) {
	return domain.EnrollmentInstallation{InstallationID: agentID, NodeID: "node-1", Status: "ACTIVE", CredentialID: "generation-1"}, nil
}

func (*httpEnrollmentStore) GetActiveInstallationByNode(_ context.Context, nodeID string) (domain.EnrollmentInstallation, error) {
	return domain.EnrollmentInstallation{InstallationID: "agent-1", NodeID: nodeID, Status: "ACTIVE", CredentialID: "generation-1"}, nil
}
