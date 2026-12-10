package port

import (
	"context"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// InventorySummarySessionSnapshot captures live OpAMP lease connectivity and
// sub-24h session heartbeats across active enrollment generations.
type InventorySummarySessionSnapshot struct {
	OnlineEnrollmentIDs        []string
	OfflineEnrollmentIDs       []string
	FreshLastSeenEnrollmentIDs []string
}

// InventorySummarySessionProvider snapshots live session state for summary aggregation.
type InventorySummarySessionProvider interface {
	InventorySnapshot(now, cutoff24h time.Time) InventorySummarySessionSnapshot
}

// InventorySummaryReader aggregates Fleet-managed inventory metrics in a single read path.
type InventorySummaryReader interface {
	GetInventorySummary(
		ctx context.Context,
		now time.Time,
		cutoff24h time.Time,
		sessions InventorySummarySessionSnapshot,
	) (domain.InventorySummary, error)
}
