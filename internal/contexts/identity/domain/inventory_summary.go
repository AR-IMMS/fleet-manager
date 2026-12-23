package domain

import (
	"math"
	"time"
)

// TrustStatusCounts holds Fleet-managed Agent counts grouped by enrollment trust status.
type TrustStatusCounts struct {
	Active  uint64
	Revoked uint64
}

// ConnectivityStatusCounts holds ACTIVE Agent counts grouped by OpAMP connectivity state.
type ConnectivityStatusCounts struct {
	Online  uint64
	Offline uint64
}

// ConfigStateCounts holds ACTIVE Agent counts grouped by V2 assignment convergence state.
type ConfigStateCounts struct {
	Converged  uint64
	Pending    uint64
	Error      uint64
	Unassigned uint64
}

// LifecycleSummary holds lifecycle and trust-status totals across all registered Agents.
type LifecycleSummary struct {
	TotalAgents         uint64
	ActiveNodes         uint64
	RecentlyEnrolled24h uint64
	ByTrustStatus       TrustStatusCounts
	PendingInvitations  uint64
}

// ConnectivitySummary holds OpAMP connectivity breakdown and staleness metrics across ACTIVE Agents.
type ConnectivitySummary struct {
	ByStatus   ConnectivityStatusCounts
	OnlineRate float64
	Stale24h   uint64
}

// ConfigurationSummary holds V2 configuration convergence counts across ACTIVE Agents.
type ConfigurationSummary struct {
	ByState ConfigStateCounts
}

// InventorySummary is a point-in-time aggregate view of Fleet-managed Agents.
type InventorySummary struct {
	GeneratedAt   time.Time
	Lifecycle     LifecycleSummary
	Connectivity  ConnectivitySummary
	Configuration ConfigurationSummary
}

// ComputeOnlineRate computes ONLINE / ACTIVE rounded to 4 decimal places (0 when ACTIVE == 0).
func ComputeOnlineRate(online, active uint64) float64 {
	if active == 0 {
		return 0
	}
	return math.Round((float64(online)/float64(active))*10000) / 10000
}

// ValidateInvariants enforces mathematical consistency across summary buckets before returning to Core.
func (s InventorySummary) ValidateInvariants() error {
	if s.GeneratedAt.IsZero() {
		return ErrEnrollmentConflict
	}
	active := s.Lifecycle.ByTrustStatus.Active
	if active+s.Lifecycle.ByTrustStatus.Revoked != s.Lifecycle.TotalAgents {
		return ErrEnrollmentConflict
	}
	if s.Lifecycle.ActiveNodes > active ||
		s.Lifecycle.RecentlyEnrolled24h > s.Lifecycle.TotalAgents {
		return ErrEnrollmentConflict
	}
	if s.Connectivity.ByStatus.Online+s.Connectivity.ByStatus.Offline != active {
		return ErrEnrollmentConflict
	}
	if s.Connectivity.Stale24h > s.Connectivity.ByStatus.Offline {
		return ErrEnrollmentConflict
	}
	if math.IsNaN(s.Connectivity.OnlineRate) || s.Connectivity.OnlineRate < 0 || s.Connectivity.OnlineRate > 1 {
		return ErrEnrollmentConflict
	}
	wantRate := ComputeOnlineRate(s.Connectivity.ByStatus.Online, active)
	if math.Abs(s.Connectivity.OnlineRate-wantRate) > 1e-9 {
		return ErrEnrollmentConflict
	}
	configSum := s.Configuration.ByState.Converged +
		s.Configuration.ByState.Pending +
		s.Configuration.ByState.Error +
		s.Configuration.ByState.Unassigned
	if configSum != active {
		return ErrEnrollmentConflict
	}
	return nil
}
