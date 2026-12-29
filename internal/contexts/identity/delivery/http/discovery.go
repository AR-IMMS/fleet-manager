package http

import (
	"errors"
	"net/http"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// DiscoveryHandler accepts authenticated host stack auto-discovery snapshots from Agents.
type DiscoveryHandler struct {
	verifier port.IdentityVerifier
	useCase  *usecase.RecordDiscoveryUseCase
}

type discoveryRequest struct {
	OS             string                 `json:"os,omitempty"`
	DockerAccess   string                 `json:"docker_access"`
	DetectedStacks []domain.DetectedStack `json:"detected_stacks"`
	ScannedAt      time.Time              `json:"scanned_at,omitempty"`
}

func (h *DiscoveryHandler) recordDiscovery(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if h.verifier == nil || h.useCase == nil {
		writeEnrollmentProblem(w, r, http.StatusServiceUnavailable, "TEMPORARY_UNAVAILABLE", "Stack discovery recording is unavailable.")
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
	var req discoveryRequest
	if !decodeEnrollmentJSON(w, r, &req) {
		return
	}
	result, err := h.useCase.Execute(r.Context(), principal.AgentID(), domain.AgentDiscovery{
		OS:             req.OS,
		DockerAccess:   req.DockerAccess,
		DetectedStacks: req.DetectedStacks,
		ScannedAt:      req.ScannedAt,
	})
	if err != nil {
		if errors.Is(err, domain.ErrInvalidDiscovery) {
			writeEnrollmentProblem(w, r, http.StatusBadRequest, "INVALID_REQUEST", "The discovery report is invalid.")
			return
		}
		writeEnrollmentError(w, r, err)
		return
	}
	writeEnrollmentJSON(w, r, http.StatusOK, result)
}
