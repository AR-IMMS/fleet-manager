package port

import (
	"context"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// EnrollmentGateTransition is the fenced snapshot Core uses for lifecycle compensation.
type EnrollmentGateTransition struct {
	NodeID               string
	OperationID          string
	Version              int64
	PreviousState        domain.EnrollmentGateStatus
	ActiveInstallationID string
	ActiveBindingID      string
}

// ChangeEnrollmentGateCommand carries a Core operation that opens or closes one Node gate.
type ChangeEnrollmentGateCommand struct {
	OperationID string
	NodeID      string
	Status      domain.EnrollmentGateStatus
}

// EnrollmentGateStore persists fenced gate operations.
type EnrollmentGateStore interface {
	ChangeGate(context.Context, ChangeEnrollmentGateCommand) (domain.EnrollmentGate, error)
	CloseGate(context.Context, string, string) (EnrollmentGateTransition, error)
	CompleteGate(context.Context, string, string, int64, domain.EnrollmentGateStatus) error
}
