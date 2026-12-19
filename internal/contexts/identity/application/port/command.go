package port

import (
	"context"
	"errors"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

var (
	// ErrRestartCommandUnsupported indicates the Agent does not advertise AcceptsRestartCommand.
	ErrRestartCommandUnsupported = errors.New("agent does not advertise OpAMP AcceptsRestartCommand capability")
	// ErrCommandSendFailed indicates sending ServerToAgentCommand failed on the active lease.
	ErrCommandSendFailed = errors.New("failed to send OpAMP command to agent")
)

// ComponentHealthEntry is a bounded normalized OpAMP ComponentHealth item.
type ComponentHealthEntry struct {
	ComponentID        string
	Kind               string
	Pipeline           string
	Status             string
	Healthy            bool
	LastError          string
	StatusTimeUnixNano uint64
}

// AgentHealthSnapshot captures the latest live OpAMP Health snapshot for an Agent.
type AgentHealthSnapshot struct {
	Live               bool
	RestartSupported   bool
	Healthy            bool
	StartTimeUnixNano  uint64
	Status             string
	LastError          string
	StatusTimeUnixNano uint64
	OS                 string
	Architecture       string
	ServiceVersion     string
	Components         []ComponentHealthEntry
	ReportedAt         time.Time
}

// HealthReportEvent carries sanitized live OpAMP Health transitions to downstream observers.
type HealthReportEvent struct {
	AgentID            domain.AgentID
	EnrollmentID       string
	Sequence           uint64
	Healthy            bool
	StartTimeUnixNano  uint64
	Status             string
	LastError          string
	StatusTimeUnixNano uint64
	ServiceVersion     string
	Components         []ComponentHealthEntry
	ReportedAt         time.Time
}

// HealthObserver receives asynchronous normalized Agent health notifications without coupling identity.
type HealthObserver interface {
	OnHealthReported(ctx context.Context, event HealthReportEvent)
}

// CommandSender dispatches typed native OpAMP commands over live Agent leases.
type CommandSender interface {
	SendRestartCommand(ctx context.Context, agentID domain.AgentID) (previousStartTimeUnixNano uint64, err error)
}

// HealthReader reads bounded live OpAMP Health evidence for an Agent.
type HealthReader interface {
	LiveHealth(agentID domain.AgentID) (AgentHealthSnapshot, bool)
}

// AgentHardwareEvent carries normalized host hardware metadata from OpAMP AgentDescription.
type AgentHardwareEvent struct {
	AgentID     domain.AgentID
	Description domain.Description
	ObservedAt  time.Time
}

// HardwareObserver receives asynchronous host hardware updates from connected Agents.
type HardwareObserver interface {
	OnAgentHardwareObserved(ctx context.Context, event AgentHardwareEvent)
}
