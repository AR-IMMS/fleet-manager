// Package restate adapts native Restate invocations to identity use cases.
package restate

import (
	"regexp"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

const (
	restateSchemaVersion = 2
	maxSafeJSInteger     = int64(9007199254740991)
)

var safeIDPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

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

// CloseGateResponse is secret-free and preserves the Restate v2 gate snapshot shape.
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

// validCloseGate validates schema version 2 and bounded Node/operation references.
func validCloseGate(version int, nodeID, operationID string) bool {
	return version == restateSchemaVersion &&
		safeIDPattern.MatchString(nodeID) &&
		safeIDPattern.MatchString(operationID)
}

// validGateVersion checks positive JS-safe integers supported by Core Restate.
func validGateVersion(version int64) bool {
	return version > 0 && version <= maxSafeJSInteger
}

// validUnlink validates v2 unlink request identities and fence version.
func validUnlink(r UnlinkRequest) bool {
	if !validCloseGate(r.SchemaVersion, r.NodeID, r.OperationID) || !validGateVersion(r.GateVersion) {
		return false
	}
	if _, err := domain.ParseAgentID(r.AgentID); err != nil {
		return false
	}
	return domain.IsValidUUIDv4(r.ExpectedBindingID)
}
