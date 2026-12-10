package usecase

import (
	"context"
	"fmt"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// GetInventorySummaryUseCase coordinates a point-in-time aggregate inventory summary.
type GetInventorySummaryUseCase struct {
	Reader   port.InventorySummaryReader
	Sessions port.InventorySummarySessionProvider
	Clock    func() time.Time
}

// Execute returns the current Fleet inventory summary after validating all count invariants.
func (u GetInventorySummaryUseCase) Execute(ctx context.Context) (domain.InventorySummary, error) {
	if u.Reader == nil {
		return domain.InventorySummary{}, domain.ErrEnrollmentUnavailable
	}
	if ctx == nil {
		return domain.InventorySummary{}, fmt.Errorf("inventory summary context is invalid")
	}
	clock := u.Clock
	if clock == nil {
		clock = func() time.Time { return time.Now().UTC() }
	}
	now := clock().UTC()
	cutoff24h := now.Add(-24 * time.Hour)

	var sessions port.InventorySummarySessionSnapshot
	if u.Sessions != nil {
		sessions = u.Sessions.InventorySnapshot(now, cutoff24h)
	}
	summary, err := u.Reader.GetInventorySummary(ctx, now, cutoff24h, sessions)
	if err != nil {
		return domain.InventorySummary{}, err
	}
	if err := summary.ValidateInvariants(); err != nil {
		return domain.InventorySummary{}, err
	}
	return summary, nil
}
