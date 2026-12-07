package grpc

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	fleetv1 "github.com/AR-IMMS/fleet-manager/internal/gen/fleet/v1"
)

const maxSafeJSInteger = int64(9007199254740991)

var safeIDPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]+$`)

func validateBoundedID(value, field string) error {
	if value == "" || len(value) > 128 || !safeIDPattern.MatchString(value) {
		return fmt.Errorf("%s is invalid", field)
	}
	return nil
}

func validateActorID(value string) error {
	if value == "" || len(value) > 128 || strings.TrimSpace(value) != value {
		return fmt.Errorf("actor_id is invalid")
	}
	return nil
}

func validateIdempotencyKey(value string) error {
	if len(value) < 16 || len(value) > 128 || strings.TrimSpace(value) != value {
		return fmt.Errorf("idempotency_key is invalid")
	}
	return nil
}

func validateGateVersion(version int64) error {
	if version <= 0 || version > maxSafeJSInteger {
		return fmt.Errorf("gate_version is invalid")
	}
	return nil
}

func validateAgentID(raw string) (domain.AgentID, error) {
	id, err := domain.ParseAgentID(raw)
	if err != nil {
		return "", fmt.Errorf("agent_id is invalid: %w", err)
	}
	return id, nil
}

func mapOperationStatus(raw string) (fleetv1.EnrollmentOperationStatus, error) {
	switch raw {
	case string(domain.InvitationPending):
		return fleetv1.EnrollmentOperationStatus_ENROLLMENT_OPERATION_STATUS_PENDING, nil
	case "EXCHANGED", string(domain.InvitationRedeemed):
		return fleetv1.EnrollmentOperationStatus_ENROLLMENT_OPERATION_STATUS_EXCHANGED, nil
	case string(domain.InvitationCancelled):
		return fleetv1.EnrollmentOperationStatus_ENROLLMENT_OPERATION_STATUS_CANCELLED, nil
	case string(domain.InvitationExpired):
		return fleetv1.EnrollmentOperationStatus_ENROLLMENT_OPERATION_STATUS_EXPIRED, nil
	default:
		return fleetv1.EnrollmentOperationStatus_ENROLLMENT_OPERATION_STATUS_UNSPECIFIED, domain.ErrEnrollmentConflict
	}
}

func mapTrustStatus(raw string) (fleetv1.TrustStatus, error) {
	switch raw {
	case string(domain.EnrollmentActive):
		return fleetv1.TrustStatus_TRUST_STATUS_ACTIVE, nil
	case string(domain.EnrollmentRevoked):
		return fleetv1.TrustStatus_TRUST_STATUS_REVOKED, nil
	case "UNKNOWN":
		return fleetv1.TrustStatus_TRUST_STATUS_UNKNOWN, nil
	default:
		return fleetv1.TrustStatus_TRUST_STATUS_UNSPECIFIED, domain.ErrEnrollmentConflict
	}
}

func mapGateState(state domain.EnrollmentGateStatus) (fleetv1.GateState, error) {
	switch state {
	case domain.EnrollmentGateOpen:
		return fleetv1.GateState_GATE_STATE_OPEN, nil
	case domain.EnrollmentGateClosed:
		return fleetv1.GateState_GATE_STATE_CLOSED, nil
	default:
		return fleetv1.GateState_GATE_STATE_UNSPECIFIED, domain.ErrEnrollmentConflict
	}
}
