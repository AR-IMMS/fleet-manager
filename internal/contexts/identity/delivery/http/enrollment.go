package http

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"github.com/AR-IMMS/fleet-manager/internal/platform/httpapi"
	"github.com/go-chi/chi/v5"
)

const maxEnrollmentRequestBytes = 32 << 10

// EnrollmentRoutes mounts Core, Agent, and optional OTLP handlers.
// It owns transport composition only; business actions live in use cases.
type EnrollmentRoutes struct {
	core  *CoreEnrollmentHandler
	agent *AgentEnrollmentHandler
	otlp  *OTLPIntrospectionHandler
}

// NewEnrollmentRoutes constructs the HTTP adapter with a trusted Core mTLS identity.
func NewEnrollmentRoutes(dependencies *EnrollmentUseCases, coreClientCN string) (*EnrollmentRoutes, error) {
	if dependencies == nil || strings.TrimSpace(coreClientCN) == "" || strings.TrimSpace(coreClientCN) != coreClientCN {
		return nil, errors.New("enrollment handler dependencies are invalid")
	}
	return &EnrollmentRoutes{
		core: &CoreEnrollmentHandler{
			coreCN:         coreClientCN,
			createUseCase:  dependencies.Create,
			cancelUseCase:  dependencies.Cancel,
			gateUseCase:    dependencies.Gate,
			queriesUseCase: dependencies.Queries,
			unlinkUseCase:  dependencies.Unlink,
		},
		agent: &AgentEnrollmentHandler{
			exchangeUseCase: dependencies.Exchange,
			recoverUseCase:  dependencies.Recover,
		},
	}, nil
}

// Mount registers provisional invitation and Agent exchange routes.
func (h *EnrollmentRoutes) Mount(router chi.Router) {
	if h.otlp != nil {
		router.Post("/internal/v1/otlp/credentials/introspect", h.otlp.introspectOTLP)
	}
	router.Post("/internal/v1/enrollment/invitations", h.core.createInvitation)
	router.Post("/internal/v1/enrollment/invitations/{invitation_id}/cancel", h.core.cancelInvitation)
	router.Post("/internal/v1/nodes/{node_id}/unlink", h.core.unlinkInstallation)
	router.Post("/internal/v1/enrollment/nodes/{node_id}/gate", h.core.changeGate)
	router.Post("/internal/v1/nodes/{node_id}/enrollment-gate/close", h.core.closeGate)
	router.Put("/internal/v1/nodes/{node_id}/enrollment-gate", h.core.completeGate)
	router.Get("/internal/v1/enrollment/operations/{operation_id}", h.core.getStatus)
	router.Get("/internal/v1/installations", h.core.listInstallations)
	router.Get("/internal/v1/installations/{agent_id}", h.core.getInstallation)
	router.Get("/internal/v1/nodes/{node_id}/active-installation", h.core.getActiveInstallation)
	router.Post("/v1/enrollment/exchanges", h.agent.exchange)
	router.Post("/v1/enrollment/recoveries", h.agent.recover)
}

func decodeEnrollmentJSON(w http.ResponseWriter, r *http.Request, target any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxEnrollmentRequestBytes)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		writeEnrollmentProblem(w, r, http.StatusBadRequest, "INVALID_REQUEST", "The request body is invalid.")
		return false
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		writeEnrollmentProblem(w, r, http.StatusBadRequest, "INVALID_REQUEST", "The request body is invalid.")
		return false
	}
	return true
}

func writeEnrollmentJSON(w http.ResponseWriter, r *http.Request, status int, value any) {
	if err := httpapi.WriteJSON(w, status, "application/json", value); err != nil && w.Header().Get("Content-Type") == "" {
		writeEnrollmentProblem(w, r, http.StatusInternalServerError, "TEMPORARY_UNAVAILABLE", "The response could not be encoded.")
	}
}

func writeEnrollmentError(w http.ResponseWriter, r *http.Request, err error) {
	status := http.StatusInternalServerError
	code := "TEMPORARY_UNAVAILABLE"
	detail := "The request could not be completed."
	switch {
	case errors.Is(err, domain.ErrEnrollmentConflict):
		status = http.StatusConflict
		code = "ENROLLMENT_CONFLICT"
		detail = "The enrollment operation conflicts with existing state."
	case errors.Is(err, domain.ErrEnrollmentNotFound):
		status = http.StatusNotFound
		code = "INVALID_REQUEST"
		detail = "The requested enrollment resource was not found."
	case errors.Is(err, domain.ErrInvitationExpired):
		status = http.StatusGone
		code = "INVITATION_REJECTED"
		detail = "The invitation is no longer valid."
	case errors.Is(err, domain.ErrInvitationRejected):
		status = http.StatusUnauthorized
		code = "INVITATION_REJECTED"
		detail = "The invitation could not be accepted."
	case errors.Is(err, domain.ErrEnrollmentRecoveryRejected):
		status = http.StatusUnauthorized
		code = "RECOVERY_REJECTED"
		detail = "The enrollment recovery request could not be verified."
	case errors.Is(err, domain.ErrEnrollmentUnavailable), errors.Is(err, domain.ErrIdentityUnavailable):
		status = http.StatusServiceUnavailable
		code = "TEMPORARY_UNAVAILABLE"
		detail = "The enrollment service is temporarily unavailable."
	case strings.Contains(err.Error(), "invalid") || strings.Contains(err.Error(), "required") || strings.Contains(err.Error(), "outside the allowed range"):
		status = http.StatusBadRequest
		code = "INVALID_REQUEST"
		detail = "The enrollment request is invalid."
	}
	writeEnrollmentProblem(w, r, status, code, detail)
}

func writeEnrollmentProblem(w http.ResponseWriter, r *http.Request, status int, code, detail string) {
	requestID := httpapi.RequestIDFromContext(r.Context())
	if requestID == "" {
		requestID = r.Header.Get(httpapi.RequestIDHeader)
	}
	problem := httpapi.Problem{
		Type: "about:blank", Title: http.StatusText(status), Status: status,
		Detail: detail, Instance: "/problems/" + url.PathEscape(requestID),
		Code: code, RequestID: requestID,
	}
	if err := httpapi.WriteProblem(w, status, problem); err != nil {
		http.Error(w, "request could not be processed", status)
	}
}

// EnrollmentUseCases holds explicit HTTP handler dependencies, not business behavior.
type EnrollmentUseCases struct {
	Create   usecase.CreateInvitationUseCase
	Cancel   usecase.CancelInvitationUseCase
	Exchange usecase.ExchangeInvitationUseCase
	Recover  usecase.RecoverEnrollmentUseCase
	Gate     usecase.ManageEnrollmentGateUseCase
	Queries  usecase.QueryEnrollmentUseCase
	Unlink   usecase.UnlinkInstallationUseCase
}
