package bootstrap

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/google/uuid"
)

type exchangeRequest struct {
	AttemptID       string `json:"enrollment_attempt_id"`
	AgentID         string `json:"agent_id"`
	InvitationToken string `json:"invitation_token"`
	RecoveryProof   string `json:"recovery_proof"`
}

type exchangeResponse struct {
	AgentID        string `json:"agent_id"`
	NodeID         string `json:"node_id"`
	CredentialID   string `json:"credential_id"`
	Credential     string `json:"credential"`
	OpAMPEndpoint  string `json:"opamp_endpoint"`
	OTLPCredential *struct {
		ID    string `json:"credential_id"`
		Token string `json:"credential"`
		Scope string `json:"credential_scope"`
	} `json:"otlp_credential,omitempty"`
}

// ExchangeInvitation redeems an invitation token through Fleet's public HTTP endpoint.
func ExchangeInvitation(
	ctx context.Context,
	client *http.Client,
	fleetHTTPURL string,
	agentID string,
	invitationToken string,
) (exchangeResponse, error) {
	proofBytes := make([]byte, 24)
	if _, err := rand.Read(proofBytes); err != nil {
		return exchangeResponse{}, fmt.Errorf("generate recovery proof: %w", err)
	}
	payload := exchangeRequest{
		AttemptID:       uuid.NewString(),
		AgentID:         agentID,
		InvitationToken: invitationToken,
		RecoveryProof:   hex.EncodeToString(proofBytes),
	}
	rawBody, err := json.Marshal(payload)
	if err != nil {
		return exchangeResponse{}, fmt.Errorf("marshal exchange request: %w", err)
	}

	endpoint := strings.TrimRight(fleetHTTPURL, "/") + "/v1/enrollment/exchanges"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawBody))
	if err != nil {
		return exchangeResponse{}, fmt.Errorf("build exchange request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return exchangeResponse{}, fmt.Errorf("POST %s: %w", endpoint, err)
	}
	defer func() { _ = resp.Body.Close() }()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return exchangeResponse{}, fmt.Errorf("read exchange response: %w", err)
	}
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return exchangeResponse{}, fmt.Errorf("exchange failed with status %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}

	var parsed exchangeResponse
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return exchangeResponse{}, fmt.Errorf("decode exchange response: %w", err)
	}
	if parsed.AgentID == "" || parsed.Credential == "" || parsed.OpAMPEndpoint == "" {
		return exchangeResponse{}, fmt.Errorf("exchange response missing required agent_id, credential, or opamp_endpoint")
	}
	return parsed, nil
}
