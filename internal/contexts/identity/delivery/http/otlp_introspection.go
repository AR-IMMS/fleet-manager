package http

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// OTLPIntrospectionHandler authenticates the ingress caller and adapts the
// secret-free credential introspection result to the private HTTP contract.
type OTLPIntrospectionHandler struct {
	useCase  *usecase.IntrospectOTLPCredentialUseCase
	clientCN string
}

type otlpIntrospectionRequest struct {
	Token string `json:"token"`
}

type otlpIntrospectionResponse struct {
	SchemaVersion int        `json:"schema_version"`
	Active        bool       `json:"active"`
	AgentID       string     `json:"agent_id,omitempty"`
	NodeID        string     `json:"node_id,omitempty"`
	CredentialID  string     `json:"credential_id,omitempty"`
	Scope         string     `json:"scope,omitempty"`
	ExpiresAt     *time.Time `json:"expires_at,omitempty"`
}

// SetOTLPIntrospection enables the private introspection route for one exact
// Gateway ingress client certificate identity.
func (h *EnrollmentRoutes) SetOTLPIntrospection(introspection *usecase.IntrospectOTLPCredentialUseCase, clientCN string) error {
	if h == nil || introspection == nil || introspection.Verifier == nil || strings.TrimSpace(clientCN) == "" || strings.TrimSpace(clientCN) != clientCN {
		return errors.New("OTLP introspection requires a distinct trusted Gateway client identity")
	}
	h.otlp = &OTLPIntrospectionHandler{useCase: introspection, clientCN: clientCN}
	return nil
}

func (h *OTLPIntrospectionHandler) introspectOTLP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.PeerCertificates) == 0 ||
		r.TLS.PeerCertificates[0].Subject.CommonName != h.clientCN {
		writeEnrollmentProblem(w, r, http.StatusUnauthorized, "INVALID_REQUEST", "The caller could not be authenticated.")
		return
	}
	var request otlpIntrospectionRequest
	if !decodeEnrollmentJSON(w, r, &request) {
		return
	}
	if len(request.Token) < 32 || len(request.Token) > 256 {
		writeEnrollmentProblem(w, r, http.StatusBadRequest, "INVALID_REQUEST", "The request body is invalid.")
		return
	}
	identity, err := h.useCase.Execute(r.Context(), request.Token)
	if errors.Is(err, domain.ErrCredentialRejected) {
		writeEnrollmentJSON(w, r, http.StatusOK, otlpIntrospectionResponse{SchemaVersion: 1, Active: false})
		return
	}
	if err != nil {
		writeEnrollmentProblem(w, r, http.StatusServiceUnavailable, "TEMPORARY_UNAVAILABLE", "The credential authority is unavailable.")
		return
	}
	if identity.AgentID == "" || identity.CredentialID == "" || identity.Scope != "otlp.write" {
		writeEnrollmentProblem(w, r, http.StatusServiceUnavailable, "TEMPORARY_UNAVAILABLE", "The credential authority returned an invalid identity.")
		return
	}
	writeEnrollmentJSON(w, r, http.StatusOK, otlpIntrospectionResponse{
		SchemaVersion: 1, Active: true, AgentID: identity.AgentID, NodeID: identity.NodeID,
		CredentialID: identity.CredentialID, Scope: identity.Scope, ExpiresAt: identity.ExpiresAt,
	})
}
