package usecase

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

type summaryFlightCall struct {
	done    chan struct{}
	summary domain.InventorySummary
	err     error
}

// InventorySummaryCache coalesces concurrent summary queries and caches validated results for ttl.
type InventorySummaryCache struct {
	mu        sync.Mutex
	ttl       time.Duration
	cached    domain.InventorySummary
	expiresAt time.Time
	hasValue  bool
	inflight  *summaryFlightCall
}

// NewInventorySummaryCache creates a bounded short-lived cache for inventory summaries.
func NewInventorySummaryCache(ttl time.Duration) *InventorySummaryCache {
	if ttl <= 0 {
		ttl = 10 * time.Second
	}
	return &InventorySummaryCache{ttl: ttl}
}

func (c *InventorySummaryCache) get(now time.Time) (domain.InventorySummary, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hasValue && now.Before(c.expiresAt) {
		return c.cached, true
	}
	return domain.InventorySummary{}, false
}

// GetInventorySummaryUseCase coordinates a point-in-time aggregate inventory summary.
type GetInventorySummaryUseCase struct {
	Reader   port.InventorySummaryReader
	Sessions port.InventorySummarySessionProvider
	Clock    func() time.Time
	Cache    *InventorySummaryCache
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
	if u.Cache == nil {
		return u.fetchAndValidate(ctx, now)
	}
	if cached, ok := u.Cache.get(now); ok {
		return cached, nil
	}
	u.Cache.mu.Lock()
	curNow := clock().UTC()
	if u.Cache.hasValue && curNow.Before(u.Cache.expiresAt) {
		cached := u.Cache.cached
		u.Cache.mu.Unlock()
		return cached, nil
	}
	if u.Cache.inflight != nil {
		call := u.Cache.inflight
		u.Cache.mu.Unlock()
		<-call.done
		return call.summary, call.err
	}
	call := &summaryFlightCall{done: make(chan struct{})}
	u.Cache.inflight = call
	u.Cache.mu.Unlock()

	summary, err := u.fetchAndValidate(ctx, curNow)
	u.Cache.mu.Lock()
	if err == nil {
		u.Cache.cached = summary
		u.Cache.expiresAt = curNow.Add(u.Cache.ttl)
		u.Cache.hasValue = true
	}
	call.summary = summary
	call.err = err
	u.Cache.inflight = nil
	close(call.done)
	u.Cache.mu.Unlock()
	return summary, err
}

func (u GetInventorySummaryUseCase) fetchAndValidate(ctx context.Context, now time.Time) (domain.InventorySummary, error) {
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
