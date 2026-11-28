package port

import "context"

// UnlinkInstallationCommand identifies an acquired gate and its exact binding.
// ExpectedBindingID is the OpAMP credential ID captured by CloseGate.
type UnlinkInstallationCommand struct {
	OperationID       string
	NodeID            string
	AgentID           string
	ExpectedBindingID string
	GateVersion       int64
}

// UnlinkStore commits credential revocation, binding release, invitation
// cancellation and the canonical outcome atomically. It never opens the gate.
type UnlinkStore interface {
	UnlinkInstallation(context.Context, UnlinkInstallationCommand) error
}
