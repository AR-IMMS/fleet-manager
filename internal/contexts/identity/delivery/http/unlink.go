package http

import (
	"net/http"
	"strings"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/go-chi/chi/v5"
)

// unlinkRequest identifies the immutable gate snapshot, not the current Agent.
type unlinkRequest struct {
	SchemaVersion     int    `json:"schema_version"`
	OperationID       string `json:"operation_id"`
	AgentID           string `json:"agent_id"`
	ExpectedBindingID string `json:"expected_binding_id"`
	GateVersion       int64  `json:"gate_version"`
}

// unlinkInstallation is restricted to the verified Core mTLS identity. A 204
// acknowledges a committed technical unlink, not completion of the Core workflow.
func (h *CoreEnrollmentHandler) unlinkInstallation(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.coreActor(r); !ok {
		writeEnrollmentProblem(w, r, http.StatusUnauthorized, "INVALID_REQUEST", "The caller could not be authenticated.")
		return
	}
	var request unlinkRequest
	if !decodeEnrollmentJSON(w, r, &request) {
		return
	}
	nodeID := chi.URLParam(r, "node_id")
	valid := request.SchemaVersion == 1 && request.GateVersion > 0 && request.OperationID == r.Header.Get("X-ARIMMS-Operation-Id")
	for _, id := range []string{nodeID, request.OperationID, request.AgentID, request.ExpectedBindingID} {
		valid = valid && id != "" && len(id) <= 128 && strings.TrimSpace(id) == id
	}
	if !valid {
		writeEnrollmentProblem(w, r, http.StatusBadRequest, "INVALID_REQUEST", "The request body is invalid.")
		return
	}
	if err := h.unlinkUseCase.Execute(r.Context(), port.UnlinkInstallationCommand{OperationID: request.OperationID, NodeID: nodeID, AgentID: request.AgentID, ExpectedBindingID: request.ExpectedBindingID, GateVersion: request.GateVersion}); err != nil {
		writeEnrollmentError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
