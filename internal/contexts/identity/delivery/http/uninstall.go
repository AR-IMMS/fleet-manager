package http

import (
	"io"
	"net/http"
	"strings"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
)

// SelfUninstallHandler handles authenticated Agent-initiated uninstall notifications.
type SelfUninstallHandler struct {
	verifier port.IdentityVerifier
	useCase  *usecase.SelfUninstallAgentUseCase
}

type selfUninstallRequest struct {
	Reason       string `json:"reason,omitempty"`
	AgentVersion string `json:"agent_version,omitempty"`
	Purge        bool   `json:"purge,omitempty"`
}

type selfUninstallResponse struct {
	Status       string `json:"status"`
	AgentID      string `json:"agent_id"`
	EnrollmentID string `json:"enrollment_id"`
	NodeID       string `json:"node_id,omitempty"`
}

func (h *SelfUninstallHandler) uninstallSelf(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if h.verifier == nil || h.useCase == nil {
		writeEnrollmentProblem(w, r, http.StatusServiceUnavailable, "TEMPORARY_UNAVAILABLE", "Self-uninstall is unavailable.")
		return
	}
	token, ok := bearerHeaderToken(r.Header.Get("Authorization"))
	if !ok {
		writeEnrollmentProblem(w, r, http.StatusUnauthorized, "CREDENTIAL_REJECTED", "Missing or invalid OpAMP bearer token.")
		return
	}
	principal, err := h.verifier.Verify(r.Context(), token)
	if err != nil {
		writeEnrollmentProblem(w, r, http.StatusUnauthorized, "CREDENTIAL_REJECTED", "The OpAMP credential could not be verified.")
		return
	}

	var req selfUninstallRequest
	if r.Body != nil && r.ContentLength != 0 {
		if !decodeEnrollmentJSON(w, r, &req) {
			return
		}
	} else if r.Body != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 16))
	}

	result, err := h.useCase.Execute(r.Context(), usecase.SelfUninstallRequest{
		AgentID:      principal.AgentID().String(),
		EnrollmentID: principal.EnrollmentID(),
		Reason:       strings.TrimSpace(req.Reason),
		AgentVersion: strings.TrimSpace(req.AgentVersion),
		Purge:        req.Purge,
	})
	if err != nil {
		writeEnrollmentError(w, r, err)
		return
	}

	writeEnrollmentJSON(w, r, http.StatusOK, selfUninstallResponse{
		Status:       result.Status,
		AgentID:      result.AgentID,
		EnrollmentID: result.EnrollmentID,
		NodeID:       result.NodeID,
	})
}
