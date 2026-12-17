package http

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// CredentialRotationHandler handles agent-initiated OTLP credential rotation
// authenticated by the agent's active OpAMP bearer token.
type CredentialRotationHandler struct {
	useCase *usecase.RotateOTLPCredentialUseCase
}

type rotateOTLPRequest struct {
	AgentID string `json:"agent_id"`
}

type rotateOTLPResponse struct {
	SchemaVersion int        `json:"schema_version"`
	ID            string     `json:"credential_id"`
	Token         string     `json:"credential"`
	Scope         string     `json:"credential_scope"`
	ExpiresAt     *time.Time `json:"credential_expires_at"`
}

func (h *CredentialRotationHandler) rotateOTLP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	token, ok := bearerHeaderToken(r.Header.Get("Authorization"))
	if !ok {
		writeEnrollmentProblem(w, r, http.StatusUnauthorized, "CREDENTIAL_REJECTED", "Missing or invalid OpAMP bearer token.")
		return
	}
	var request rotateOTLPRequest
	if !decodeEnrollmentJSON(w, r, &request) {
		return
	}
	if strings.TrimSpace(request.AgentID) == "" {
		writeEnrollmentProblem(w, r, http.StatusBadRequest, "INVALID_REQUEST", "agent_id is required.")
		return
	}
	cred, err := h.useCase.Execute(r.Context(), token, request.AgentID)
	if err != nil {
		if errors.Is(err, domain.ErrCredentialRejected) {
			writeEnrollmentProblem(w, r, http.StatusUnauthorized, "CREDENTIAL_REJECTED", "The OpAMP credential could not be verified.")
			return
		}
		writeEnrollmentError(w, r, err)
		return
	}
	writeEnrollmentJSON(w, r, http.StatusOK, rotateOTLPResponse{
		SchemaVersion: 1,
		ID:            cred.ID,
		Token:         cred.Token,
		Scope:         cred.Scope,
		ExpiresAt:     cred.ExpiresAt,
	})
}

func bearerHeaderToken(header string) (string, bool) {
	parts := strings.SplitN(strings.TrimSpace(header), " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return "", false
	}
	token := strings.TrimSpace(parts[1])
	if len(token) < 32 || len(token) > 256 {
		return "", false
	}
	return token, true
}
