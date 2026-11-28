package http

import (
	"net/http"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"github.com/go-chi/chi/v5"
)

// CoreEnrollmentHandler handles trusted Core enrollment and lifecycle operations.
type CoreEnrollmentHandler struct {
	coreCN         string
	createUseCase  usecase.CreateInvitationUseCase
	cancelUseCase  usecase.CancelInvitationUseCase
	gateUseCase    usecase.ManageEnrollmentGateUseCase
	queriesUseCase usecase.QueryEnrollmentUseCase
	revokeUseCase  usecase.RevokeAgentCredentialsUseCase
}

type createInvitationRequest struct {
	SchemaVersion int    `json:"schema_version"`
	OperationID   string `json:"operation_id"`
	NodeID        string `json:"node_id"`
	TTLSeconds    *int64 `json:"requested_ttl_seconds,omitempty"`
}

type createInvitationResponse struct {
	SchemaVersion int       `json:"schema_version"`
	OperationID   string    `json:"operation_id"`
	InvitationID  string    `json:"invitation_id"`
	Invitation    string    `json:"invitation_token"`
	NodeID        string    `json:"node_id"`
	Status        string    `json:"status"`
	ExpiresAt     time.Time `json:"expires_at"`
}

type cancelInvitationRequest struct {
	SchemaVersion int    `json:"schema_version"`
	OperationID   string `json:"operation_id"`
}

type changeGateRequest struct {
	OperationID string `json:"operation_id"`
	Status      string `json:"status"`
}

type changeGateResponse struct {
	NodeID        string   `json:"node_id"`
	Status        string   `json:"status"`
	OperationID   string   `json:"operation_id"`
	Version       int64    `json:"version"`
	BoundAgentIDs []string `json:"bound_agent_ids"`
}

type completeGateRequest struct {
	SchemaVersion int    `json:"schema_version"`
	OperationID   string `json:"operation_id"`
	Version       int64  `json:"version"`
	State         string `json:"state"`
}

type activeBindingResponse struct {
	InstallationID string `json:"installation_id"`
	BindingID      string `json:"binding_id"`
}

type closeGateResponse struct {
	NodeID        string                 `json:"node_id"`
	OperationID   string                 `json:"operation_id"`
	Version       int64                  `json:"version"`
	PreviousState string                 `json:"previous_state"`
	ActiveBinding *activeBindingResponse `json:"active_binding"`
}

type enrollmentStatusResponse struct {
	SchemaVersion int    `json:"schema_version"`
	OperationID   string `json:"operation_id"`
	InvitationID  string `json:"invitation_id"`
	NodeID        string `json:"node_id"`
	Status        string `json:"status"`
	AgentID       string `json:"agent_id,omitempty"`
	CredentialID  string `json:"credential_id,omitempty"`
}

type installationResponse struct {
	InstallationID string `json:"installation_id"`
	NodeID         string `json:"node_id"`
	Status         string `json:"status"`
}

func (h *CoreEnrollmentHandler) createInvitation(w http.ResponseWriter, r *http.Request) {
	corePrincipalID, ok := h.coreActor(r)
	if !ok {
		writeEnrollmentProblem(w, r, http.StatusUnauthorized, "INVALID_REQUEST", "The caller could not be authenticated.")
		return
	}
	var request createInvitationRequest
	if !decodeEnrollmentJSON(w, r, &request) {
		return
	}
	operationID := r.Header.Get("X-ARIMMS-Operation-Id")
	idempotencyKey := r.Header.Get("Idempotency-Key")
	actorID := r.Header.Get("X-ARIMMS-Actor-Id")
	if request.SchemaVersion != 1 || operationID == "" || operationID != request.OperationID || len(operationID) > 128 ||
		len(idempotencyKey) < 16 || len(idempotencyKey) > 128 || len(actorID) == 0 || len(actorID) > 128 ||
		strings.TrimSpace(actorID) != actorID {
		writeEnrollmentProblem(w, r, http.StatusBadRequest, "INVALID_REQUEST", "The request body is invalid.")
		return
	}
	var requestedTTL time.Duration
	if request.TTLSeconds != nil {
		if *request.TTLSeconds < 60 || *request.TTLSeconds > 86400 {
			writeEnrollmentProblem(w, r, http.StatusBadRequest, "INVALID_REQUEST", "The request body is invalid.")
			return
		}
		requestedTTL = time.Duration(*request.TTLSeconds) * time.Second
	}
	result, err := h.createUseCase.Execute(r.Context(), usecase.CreateInvitationCommand{
		OperationID: operationID, CorePrincipalID: corePrincipalID, IdempotencyKey: idempotencyKey,
		ActorID: actorID, NodeID: request.NodeID, RequestedTTL: requestedTTL,
	})
	if err != nil {
		writeEnrollmentError(w, r, err)
		return
	}
	status := http.StatusCreated
	if result.Replayed {
		status = http.StatusOK
	}
	w.Header().Set("Cache-Control", "no-store")
	writeEnrollmentJSON(w, r, status, createInvitationResponse{
		SchemaVersion: 1,
		OperationID:   result.OperationID, InvitationID: result.InvitationID,
		Invitation: result.Secret, NodeID: result.NodeID, Status: string(result.Status), ExpiresAt: result.ExpiresAt,
	})
}

func (h *CoreEnrollmentHandler) cancelInvitation(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.coreActor(r); !ok {
		writeEnrollmentProblem(w, r, http.StatusUnauthorized, "INVALID_REQUEST", "The caller could not be authenticated.")
		return
	}
	var request cancelInvitationRequest
	if !decodeEnrollmentJSON(w, r, &request) {
		return
	}
	if request.SchemaVersion != 1 || request.OperationID == "" || request.OperationID != r.Header.Get("X-ARIMMS-Operation-Id") {
		writeEnrollmentProblem(w, r, http.StatusBadRequest, "INVALID_REQUEST", "The request body is invalid.")
		return
	}
	if err := h.cancelUseCase.Execute(r.Context(), chi.URLParam(r, "invitation_id"), request.OperationID); err != nil {
		writeEnrollmentError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *CoreEnrollmentHandler) revokeAgent(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.coreActor(r); !ok {
		writeEnrollmentProblem(w, r, http.StatusUnauthorized, "INVALID_REQUEST", "The caller could not be authenticated.")
		return
	}
	if err := h.revokeUseCase.Execute(r.Context(), chi.URLParam(r, "agent_id")); err != nil {
		writeEnrollmentError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *CoreEnrollmentHandler) changeGate(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.coreActor(r); !ok {
		writeEnrollmentProblem(w, r, http.StatusUnauthorized, "INVALID_REQUEST", "The caller could not be authenticated.")
		return
	}
	var request changeGateRequest
	if !decodeEnrollmentJSON(w, r, &request) {
		return
	}
	result, err := h.gateUseCase.Change(r.Context(), port.ChangeEnrollmentGateCommand{
		OperationID: request.OperationID, NodeID: chi.URLParam(r, "node_id"),
		Status: domain.EnrollmentGateStatus(request.Status),
	})
	if err != nil {
		writeEnrollmentError(w, r, err)
		return
	}
	writeEnrollmentJSON(w, r, http.StatusOK, changeGateResponse{
		NodeID: result.NodeID, Status: string(result.Status), OperationID: result.OperationID,
		Version: result.Version, BoundAgentIDs: result.BoundAgentIDs,
	})
}

func (h *CoreEnrollmentHandler) closeGate(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.coreActor(r); !ok {
		writeEnrollmentProblem(w, r, http.StatusUnauthorized, "INVALID_REQUEST", "The caller could not be authenticated.")
		return
	}
	operationID := r.Header.Get("X-ARIMMS-Operation-Id")
	if operationID == "" {
		writeEnrollmentProblem(w, r, http.StatusBadRequest, "INVALID_REQUEST", "The request body is invalid.")
		return
	}
	transition, err := h.gateUseCase.Close(r.Context(), chi.URLParam(r, "node_id"), operationID)
	if err != nil {
		writeEnrollmentError(w, r, err)
		return
	}
	var binding *activeBindingResponse
	if transition.ActiveInstallationID != "" && transition.ActiveBindingID != "" {
		binding = &activeBindingResponse{InstallationID: transition.ActiveInstallationID, BindingID: transition.ActiveBindingID}
	}
	writeEnrollmentJSON(w, r, http.StatusOK, closeGateResponse{NodeID: transition.NodeID, OperationID: transition.OperationID, Version: transition.Version, PreviousState: string(transition.PreviousState), ActiveBinding: binding})
}

func (h *CoreEnrollmentHandler) completeGate(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.coreActor(r); !ok {
		writeEnrollmentProblem(w, r, http.StatusUnauthorized, "INVALID_REQUEST", "The caller could not be authenticated.")
		return
	}
	var request completeGateRequest
	if !decodeEnrollmentJSON(w, r, &request) {
		return
	}
	if request.SchemaVersion != 1 || request.OperationID == "" || request.OperationID != r.Header.Get("X-ARIMMS-Operation-Id") {
		writeEnrollmentProblem(w, r, http.StatusBadRequest, "INVALID_REQUEST", "The request body is invalid.")
		return
	}
	if err := h.gateUseCase.Complete(r.Context(), chi.URLParam(r, "node_id"), request.OperationID, request.Version, domain.EnrollmentGateStatus(request.State)); err != nil {
		writeEnrollmentError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *CoreEnrollmentHandler) getStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.coreActor(r); !ok {
		writeEnrollmentProblem(w, r, http.StatusUnauthorized, "INVALID_REQUEST", "The caller could not be authenticated.")
		return
	}
	status, err := h.queriesUseCase.GetStatus(r.Context(), chi.URLParam(r, "operation_id"))
	if err != nil {
		writeEnrollmentError(w, r, err)
		return
	}
	writeEnrollmentJSON(w, r, http.StatusOK, enrollmentStatusResponse{
		SchemaVersion: 1, OperationID: status.OperationID, InvitationID: status.InvitationID,
		NodeID: status.NodeID, Status: status.Status,
		AgentID: status.AgentID, CredentialID: status.CredentialID,
	})
}

func (h *CoreEnrollmentHandler) getInstallation(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.coreActor(r); !ok {
		writeEnrollmentProblem(w, r, http.StatusUnauthorized, "INVALID_REQUEST", "The caller could not be authenticated.")
		return
	}
	installation, err := h.queriesUseCase.GetInstallationByAgentID(r.Context(), chi.URLParam(r, "agent_id"))
	if err != nil {
		writeEnrollmentError(w, r, err)
		return
	}
	writeEnrollmentJSON(w, r, http.StatusOK, installationResponse{
		InstallationID: installation.InstallationID, NodeID: installation.NodeID, Status: installation.Status,
	})
}

func (h *CoreEnrollmentHandler) getActiveInstallation(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.coreActor(r); !ok {
		writeEnrollmentProblem(w, r, http.StatusUnauthorized, "INVALID_REQUEST", "The caller could not be authenticated.")
		return
	}
	installation, err := h.queriesUseCase.GetActiveInstallationByNode(r.Context(), chi.URLParam(r, "node_id"))
	if err != nil {
		writeEnrollmentError(w, r, err)
		return
	}
	writeEnrollmentJSON(w, r, http.StatusOK, installationResponse{
		InstallationID: installation.InstallationID, NodeID: installation.NodeID, Status: installation.Status,
	})
}

func (h *CoreEnrollmentHandler) coreActor(r *http.Request) (string, bool) {
	if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.PeerCertificates) == 0 {
		return "", false
	}
	actor := r.TLS.PeerCertificates[0].Subject.CommonName
	if actor != h.coreCN {
		return "", false
	}
	return actor, true
}
