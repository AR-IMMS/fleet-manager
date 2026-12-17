package http

import (
	"net/http"
	"strings"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
)

// PackageStatusHandler accepts Mode B remote binary upgrade status updates from enrolled Agents.
type PackageStatusHandler struct {
	verifier port.IdentityVerifier
	recorder port.PackageStatusRecorder
}

type packageStatusRequest struct {
	OperationID     string `json:"operation_id"`
	PackageName     string `json:"package_name"`
	Status          string `json:"status"`
	AgentHasVersion string `json:"agent_has_version,omitempty"`
	AgentHasHash    string `json:"agent_has_hash,omitempty"`
	ErrorMessage    string `json:"error_message,omitempty"`
	RolledBack      bool   `json:"rolled_back,omitempty"`
}

func (h *PackageStatusHandler) reportPackageStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if h.verifier == nil || h.recorder == nil {
		writeEnrollmentProblem(w, r, http.StatusServiceUnavailable, "TEMPORARY_UNAVAILABLE", "Package status recording is unavailable.")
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
	var req packageStatusRequest
	if !decodeEnrollmentJSON(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.OperationID) == "" || strings.TrimSpace(req.Status) == "" {
		writeEnrollmentProblem(w, r, http.StatusBadRequest, "INVALID_REQUEST", "operation_id and status are required.")
		return
	}
	if err := h.recorder.RecordPackageStatus(r.Context(), port.AgentPackageStatusReport{
		AgentID:         principal.AgentID().String(),
		OperationID:     strings.TrimSpace(req.OperationID),
		PackageName:     strings.TrimSpace(req.PackageName),
		Status:          strings.TrimSpace(req.Status),
		AgentHasVersion: strings.TrimSpace(req.AgentHasVersion),
		AgentHasHash:    strings.TrimSpace(req.AgentHasHash),
		ErrorMessage:    strings.TrimSpace(req.ErrorMessage),
		RolledBack:      req.RolledBack,
	}); err != nil {
		writeEnrollmentError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
