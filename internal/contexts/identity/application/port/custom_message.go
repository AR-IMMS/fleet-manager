package port

import (
	"context"
	"errors"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// MaxCustomMessageBytes bounds any OpAMP CustomMessage payload sent or matched by Fleet.
const MaxCustomMessageBytes = 262144

var (
	ErrCapabilityUnsupported        = errors.New("agent does not advertise required OpAMP custom capability")
	ErrCustomMessageTimeout         = errors.New("timed out waiting for OpAMP CustomMessage response")
	ErrCustomMessagePayloadTooLarge = errors.New("OpAMP CustomMessage payload exceeds 256KB bound")
	ErrCustomMessageBusy            = errors.New("too many concurrent CustomMessage requests in flight for agent")
)

// CustomMessageRequest represents a bounded synchronous RPC over OpAMP CustomMessage.
type CustomMessageRequest struct {
	AgentID       domain.AgentID
	Capability    string
	Type          string
	CorrelationID string
	Data          []byte
}

// CustomMessageResponse carries the matched correlation response from an OpAMP Agent.
type CustomMessageResponse struct {
	Capability string
	Type       string
	Data       []byte
}

// CustomMessageSender abstracts bounded synchronous request/reply over live OpAMP leases.
type CustomMessageSender interface {
	SendCustomMessage(ctx context.Context, req CustomMessageRequest) (CustomMessageResponse, error)
}
