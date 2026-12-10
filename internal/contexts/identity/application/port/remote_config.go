package port

import (
	"context"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// RemoteConfigReport is a bounded, secret-free protocol event emitted when an
// authenticated OpAMP Agent reports remote config status, effective config hash,
// or health transitions.
type RemoteConfigReport struct {
	AgentID                domain.AgentID
	EnrollmentID           string
	Sequence               uint64
	HasRemoteConfigStatus  bool
	ReportedHashHex        string
	Status                 string
	ErrorMessage           string
	EffectiveConfigPresent bool
	EffectiveConfigHashHex string
	HasHealth              bool
	CollectorHealthy       bool
	CurrentHealthy         bool
	ReportedAt             time.Time
}

// RemoteConfigObserver receives bounded RemoteConfig/EffectiveConfig reports
// without introducing a reverse dependency from identity to downstream contexts.
type RemoteConfigObserver interface {
	OnRemoteConfigReported(ctx context.Context, report RemoteConfigReport)
}
