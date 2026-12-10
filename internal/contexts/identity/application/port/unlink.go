package port

import (
	"context"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// UnlinkInstallationCommand identifies an acquired gate and its exact binding.
// ExpectedBindingID is the enrollment ID captured by CloseGate.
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

// EnrollmentSessionInvalidator fences process-local sessions after committed unlink.
type EnrollmentSessionInvalidator interface {
	InvalidateEnrollment(domain.AgentID, string)
}
