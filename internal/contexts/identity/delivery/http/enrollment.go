package http

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"github.com/AR-IMMS/fleet-manager/internal/platform/httpapi"
	"github.com/go-chi/chi/v5"
)

const maxEnrollmentRequestBytes = 32 << 10

// EnrollmentRoutes mounts Agent enrollment and optional OTLP introspection handlers.
// It owns transport composition only; business actions live in use cases.
type EnrollmentRoutes struct {
	agent          *AgentEnrollmentHandler
	otlp           *OTLPIntrospectionHandler
	rotate         *CredentialRotationHandler
	desiredPackage *DesiredPackageHandler
	packageStatus  *PackageStatusHandler
	uninstall      *SelfUninstallHandler
	discovery      *DiscoveryHandler
}

// NewEnrollmentRoutes constructs the Agent and OTLP HTTP routes.
func NewEnrollmentRoutes(dependencies *EnrollmentUseCases) (*EnrollmentRoutes, error) {
	if dependencies == nil {
		return nil, errors.New("enrollment handler dependencies are invalid")
	}
	routes := &EnrollmentRoutes{
		agent: &AgentEnrollmentHandler{
			exchangeUseCase: dependencies.Exchange,
			recoverUseCase:  dependencies.Recover,
		},
	}
	if dependencies.RotateOTLP != nil {
		routes.rotate = &CredentialRotationHandler{useCase: dependencies.RotateOTLP}
	}
	if dependencies.Verifier != nil {
		routes.desiredPackage = &DesiredPackageHandler{
			verifier: dependencies.Verifier,
			perAgent: dependencies.PerAgentDesiredPackages,
			catalog:  dependencies.DesiredPackages,
		}
		if dependencies.PackageStatusRecorder != nil {
			routes.packageStatus = &PackageStatusHandler{
				verifier: dependencies.Verifier,
				recorder: dependencies.PackageStatusRecorder,
			}
		}
		if dependencies.SelfUninstall != nil {
			routes.uninstall = &SelfUninstallHandler{
				verifier: dependencies.Verifier,
				useCase:  dependencies.SelfUninstall,
			}
		}
		if dependencies.RecordDiscovery != nil {
			routes.discovery = &DiscoveryHandler{
				verifier: dependencies.Verifier,
				useCase:  dependencies.RecordDiscovery,
			}
		}
	}
	return routes, nil
}

// Mount registers Agent exchange/recovery and OTLP introspection routes.
func (h *EnrollmentRoutes) Mount(router chi.Router) {
	if h.otlp != nil {
		router.Post("/internal/v1/otlp/credentials/introspect", h.otlp.introspectOTLP)
	}
	if h.rotate != nil {
		router.Post("/v1/credentials/rotate", h.rotate.rotateOTLP)
	}
	if h.desiredPackage != nil {
		router.Get("/v1/agents/self/desired-package", h.desiredPackage.desiredPackage)
	}
	if h.packageStatus != nil {
		router.Post("/v1/agents/self/package-status", h.packageStatus.reportPackageStatus)
	}
	if h.uninstall != nil {
		router.Post("/v1/agents/self/uninstall", h.uninstall.uninstallSelf)
	}
	if h.discovery != nil {
		router.Post("/v1/agents/self/discovery", h.discovery.recordDiscovery)
	}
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
	Exchange                usecase.ExchangeInvitationUseCase
	Recover                 usecase.RecoverEnrollmentUseCase
	RotateOTLP              *usecase.RotateOTLPCredentialUseCase
	Verifier                port.IdentityVerifier
	DesiredPackages         *DesiredPackageCatalog
	PerAgentDesiredPackages port.PerAgentDesiredPackageReader
	PackageStatusRecorder   port.PackageStatusRecorder
	SelfUninstall           *usecase.SelfUninstallAgentUseCase
	RecordDiscovery         *usecase.RecordDiscoveryUseCase
}
