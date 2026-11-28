package http

import (
	"net/http"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// AgentEnrollmentHandler handles public invitation exchange and recovery.
type AgentEnrollmentHandler struct {
	exchangeUseCase usecase.ExchangeInvitationUseCase
	recoverUseCase  usecase.RecoverEnrollmentUseCase
}

type exchangeRequest struct {
	AttemptID       string `json:"enrollment_attempt_id"`
	AgentID         string `json:"agent_id"`
	InvitationToken string `json:"invitation_token"`
	RecoveryProof   string `json:"recovery_proof"`
}

type exchangeResponse struct {
	AgentID             string                  `json:"agent_id"`
	NodeID              string                  `json:"node_id"`
	CredentialID        string                  `json:"credential_id"`
	Credential          string                  `json:"credential"`
	CredentialScope     string                  `json:"credential_scope"`
	OpAMPEndpoint       string                  `json:"opamp_endpoint"`
	CredentialExpiresAt *time.Time              `json:"credential_expires_at"`
	OTLPCredential      *otlpCredentialResponse `json:"otlp_credential,omitempty"`
}

type otlpCredentialResponse struct {
	ID        string     `json:"credential_id"`
	Token     string     `json:"credential"`
	Scope     string     `json:"credential_scope"`
	ExpiresAt *time.Time `json:"credential_expires_at"`
}

func enrollmentExchangeResponse(result domain.EnrollmentResult) exchangeResponse {
	response := exchangeResponse{
		AgentID: result.AgentID, NodeID: result.NodeID, CredentialID: result.CredentialID,
		Credential: result.Credential, CredentialScope: "opamp.connect", OpAMPEndpoint: result.OpAMPEndpoint,
		CredentialExpiresAt: result.CredentialExpiresAt,
	}
	if result.OTLPCredential != nil {
		response.OTLPCredential = &otlpCredentialResponse{
			ID: result.OTLPCredential.ID, Token: result.OTLPCredential.Token,
			Scope: result.OTLPCredential.Scope, ExpiresAt: result.OTLPCredential.ExpiresAt,
		}
	}
	return response
}

type recoveryRequest struct {
	AttemptID     string `json:"enrollment_attempt_id"`
	AgentID       string `json:"agent_id"`
	RecoveryProof string `json:"recovery_proof"`
}

func (h *AgentEnrollmentHandler) exchange(w http.ResponseWriter, r *http.Request) {
	var request exchangeRequest
	if !decodeEnrollmentJSON(w, r, &request) {
		return
	}
	result, err := h.exchangeUseCase.Execute(r.Context(), usecase.ExchangeInvitationCommand{
		AttemptID: request.AttemptID, AgentID: request.AgentID,
		InvitationToken: request.InvitationToken, RecoveryProof: request.RecoveryProof,
	})
	if err != nil {
		writeEnrollmentError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeEnrollmentJSON(w, r, http.StatusCreated, enrollmentExchangeResponse(result))
}

func (h *AgentEnrollmentHandler) recover(w http.ResponseWriter, r *http.Request) {
	var request recoveryRequest
	if !decodeEnrollmentJSON(w, r, &request) {
		return
	}
	result, err := h.recoverUseCase.Execute(r.Context(), request.AttemptID, request.AgentID, request.RecoveryProof)
	if err != nil {
		writeEnrollmentError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeEnrollmentJSON(w, r, http.StatusOK, enrollmentExchangeResponse(result))
}
