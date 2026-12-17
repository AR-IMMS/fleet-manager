// Package port defines outbound application boundaries for operations use cases.
package port

import (
	"context"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/domain"
)

// CustomMessageClient sends bounded synchronous request/reply frames over OpAMP CustomMessage.
type CustomMessageClient interface {
	SendCustomMessage(ctx context.Context, agentID, capability, msgType, correlationID string, payload []byte) (responseData []byte, err error)
}

// PreviewExecutor runs draft processors inside a zero-network ephemeral ar-imms-otelcol sandbox.
type PreviewExecutor interface {
	Execute(ctx context.Context, signal string, snapshotItems []string, draftProcessorYAML string) (afterItems []string, warnings []string, err error)
}

// AgentLiveHealth mirrors live OpAMP ComponentHealth and runtime platform state needed by Operations.
type AgentLiveHealth struct {
	Live               bool
	RestartSupported   bool
	Healthy            bool
	StartTimeUnixNano  uint64
	Status             string
	StatusTimeUnixNano uint64
	LastError          string
	OS                 string
	Architecture       string
	ServiceVersion     string
	Components         []domain.ComponentHealth
	ReportedAt         time.Time
}

// AgentControlClient abstracts native OpAMP control & live health lookup over identity.Registry.
type AgentControlClient interface {
	LiveHealth(agentID string) (AgentLiveHealth, bool)
	SendRestartCommand(ctx context.Context, agentID string) (previousStartTimeUnixNano uint64, err error)
}

// RestartOperationStore persists restart operations, idempotency keys, and cooldown windows.
type RestartOperationStore interface {
	GetByID(ctx context.Context, operationID string) (domain.RestartOperation, error)
	GetByIdempotencyKey(ctx context.Context, idempotencyKey string) (domain.RestartOperation, bool, error)
	LatestForAgent(ctx context.Context, agentID string) (domain.RestartOperation, bool, error)
	CreatePending(ctx context.Context, op domain.RestartOperation) error
	UpdateVerification(ctx context.Context, op domain.RestartOperation) error
	FindPendingByAgent(ctx context.Context, agentID string) ([]domain.RestartOperation, error)
}

// PackageReleaseStore resolves immutable binary artifact releases by (package_name, version, os, arch).
type PackageReleaseStore interface {
	Resolve(ctx context.Context, packageName, version, osName, arch string) (domain.PackageRelease, error)
	Upsert(ctx context.Context, rel domain.PackageRelease) (domain.PackageRelease, error)
}

// AgentDesiredPackageStore persists active Mode B per-agent desired upgrade directives.
type AgentDesiredPackageStore interface {
	UpsertActive(ctx context.Context, pkg domain.AgentDesiredPackage) error
	GetActive(ctx context.Context, agentID string) (domain.AgentDesiredPackage, bool, error)
	MarkTerminal(ctx context.Context, agentID, operationID string, state domain.DesiredPackageState, updatedAt time.Time) error
}

// ArtifactPresigner creates temporary download URLs for object keys stored in MinIO or Cloudflare R2.
type ArtifactPresigner interface {
	PresignGetObject(objectKey string, now time.Time) (string, error)
}

// AuditEmitter records centralized Fleet audit events (for example via NATS JetStream).
type AuditEmitter func(ctx context.Context, action, resourceType, resourceID string, meta map[string]string)
