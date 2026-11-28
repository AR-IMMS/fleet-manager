// Package restate adapts native Restate invocations to identity use cases.
package restate

import "strings"

// CloseGateRequest identifies a stable lifecycle operation across all retries.
type CloseGateRequest struct {
	SchemaVersion int    `json:"schema_version"`
	NodeID        string `json:"node_id"`
	OperationID   string `json:"operation_id"`
}

// ActiveBinding is the immutable technical binding captured during acquisition.
type ActiveBinding struct {
	InstallationID string `json:"installation_id"`
	BindingID      string `json:"binding_id"`
}

// CloseGateResponse is secret-free and mirrors the existing HTTP snapshot.
type CloseGateResponse struct {
	NodeID        string         `json:"node_id"`
	OperationID   string         `json:"operation_id"`
	Version       int64          `json:"version"`
	PreviousState string         `json:"previous_state"`
	ActiveBinding *ActiveBinding `json:"active_binding"`
}

// UnlinkRequest carries the exact acquisition fence; it never targets an Agent
// by identity alone.
type UnlinkRequest struct {
	SchemaVersion     int    `json:"schema_version"`
	NodeID            string `json:"node_id"`
	OperationID       string `json:"operation_id"`
	AgentID           string `json:"agent_id"`
	ExpectedBindingID string `json:"expected_binding_id"`
	GateVersion       int64  `json:"gate_version"`
}

// CompleteGateRequest releases only the matching gate ownership.
type CompleteGateRequest struct {
	SchemaVersion int    `json:"schema_version"`
	NodeID        string `json:"node_id"`
	OperationID   string `json:"operation_id"`
	Version       int64  `json:"version"`
	State         string `json:"state"`
}

// Completion acknowledges a technical step, never overall workflow completion.
type Completion struct {
	Completed bool `json:"completed"`
}

// validIdentity applies the same bounded identity shape as the HTTP adapter.
func validIdentity(version int, ids ...string) bool {
	if version != 1 {
		return false
	}
	for _, id := range ids {
		if id == "" || len(id) > 128 || strings.TrimSpace(id) != id {
			return false
		}
	}
	return true
}
