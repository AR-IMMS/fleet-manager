package domain

import "time"

// TrustStatusCounts holds Fleet-managed Agent counts grouped by enrollment trust status.
type TrustStatusCounts struct {
	Active  uint64
	Revoked uint64
	Unknown uint64
}

// ConfigStateCounts holds ACTIVE Fleet-managed Agent counts grouped by rollout assignment state bucket.
type ConfigStateCounts struct {
	Effective       uint64
	InProgress      uint64
	Failed          uint64
	DriftOrConflict uint64
	Unassigned      uint64
}

// InventorySummary is a point-in-time aggregate view of Fleet-managed Agents.
type InventorySummary struct {
	GeneratedAt                     time.Time
	TotalAgents                     uint64
	ActiveNodes                     uint64
	OnlineActiveAgents              uint64
	OfflineActiveAgents             uint64
	UnknownConnectivityActiveAgents uint64
	StaleAgents24h                  uint64
	RecentlyEnrolled24h             uint64
	ByStatus                        TrustStatusCounts
	ByConfigState                   ConfigStateCounts
}

// ValidateInvariants enforces mathematical consistency across summary buckets before returning to Core.
func (s InventorySummary) ValidateInvariants() error {
	if s.GeneratedAt.IsZero() {
		return ErrEnrollmentConflict
	}
	if s.ByStatus.Active+s.ByStatus.Revoked+s.ByStatus.Unknown != s.TotalAgents {
		return ErrEnrollmentConflict
	}
	if s.OnlineActiveAgents+s.OfflineActiveAgents+s.UnknownConnectivityActiveAgents != s.ByStatus.Active {
		return ErrEnrollmentConflict
	}
	configSum := s.ByConfigState.Effective +
		s.ByConfigState.InProgress +
		s.ByConfigState.Failed +
		s.ByConfigState.DriftOrConflict +
		s.ByConfigState.Unassigned
	if configSum != s.ByStatus.Active {
		return ErrEnrollmentConflict
	}
	if s.ActiveNodes > s.ByStatus.Active ||
		s.StaleAgents24h > s.ByStatus.Active ||
		s.RecentlyEnrolled24h > s.TotalAgents {
		return ErrEnrollmentConflict
	}
	return nil
}
