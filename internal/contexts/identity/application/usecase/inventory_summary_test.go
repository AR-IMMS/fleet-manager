package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

type stubSummaryReader struct {
	gotNow      time.Time
	gotCutoff   time.Time
	gotSessions port.InventorySummarySessionSnapshot
	resp        domain.InventorySummary
	err         error
}

func (s *stubSummaryReader) GetInventorySummary(
	_ context.Context,
	now time.Time,
	cutoff24h time.Time,
	sessions port.InventorySummarySessionSnapshot,
) (domain.InventorySummary, error) {
	s.gotNow = now
	s.gotCutoff = cutoff24h
	s.gotSessions = sessions
	return s.resp, s.err
}

type stubSummarySessionProvider struct {
	gotNow    time.Time
	gotCutoff time.Time
	snap      port.InventorySummarySessionSnapshot
}

func (s *stubSummarySessionProvider) InventorySnapshot(now, cutoff24h time.Time) port.InventorySummarySessionSnapshot {
	s.gotNow = now
	s.gotCutoff = cutoff24h
	return s.snap
}

func TestGetInventorySummaryUseCase_Success(t *testing.T) {
	fixedNow := time.Date(2026, 12, 10, 15, 30, 0, 0, time.UTC)
	sessions := &stubSummarySessionProvider{
		snap: port.InventorySummarySessionSnapshot{
			OnlineEnrollmentIDs:        []string{"e-1"},
			OfflineEnrollmentIDs:       []string{"e-2"},
			FreshLastSeenEnrollmentIDs: []string{"e-1", "e-2"},
		},
	}
	want := domain.InventorySummary{
		GeneratedAt: fixedNow,
		Lifecycle: domain.LifecycleSummary{
			TotalAgents:         4,
			ActiveNodes:         3,
			RecentlyEnrolled24h: 3,
			ByTrustStatus:       domain.TrustStatusCounts{Active: 3, Revoked: 1},
		},
		Connectivity: domain.ConnectivitySummary{
			ByStatus:   domain.ConnectivityStatusCounts{Online: 1, Offline: 2},
			OnlineRate: 0.3333,
			Stale24h:   1,
		},
		Configuration: domain.ConfigurationSummary{
			ByState: domain.ConfigStateCounts{Converged: 1, Pending: 1, Error: 0, Unassigned: 1},
		},
	}
	reader := &stubSummaryReader{resp: want}

	uc := GetInventorySummaryUseCase{
		Reader:   reader,
		Sessions: sessions,
		Clock:    func() time.Time { return fixedNow },
	}
	got, err := uc.Execute(context.Background())
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if !reader.gotNow.Equal(fixedNow) || !reader.gotCutoff.Equal(fixedNow.Add(-24*time.Hour)) {
		t.Fatalf("unexpected reader window: now=%v cutoff=%v", reader.gotNow, reader.gotCutoff)
	}
	if !sessions.gotNow.Equal(fixedNow) || !sessions.gotCutoff.Equal(fixedNow.Add(-24*time.Hour)) {
		t.Fatalf("unexpected session window: now=%v cutoff=%v", sessions.gotNow, sessions.gotCutoff)
	}
	if got != want {
		t.Fatalf("got = %+v, want %+v", got, want)
	}
}

func TestGetInventorySummaryUseCase_FailsClosedOnInvariantViolation(t *testing.T) {
	fixedNow := time.Date(2026, 12, 10, 15, 30, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		resp domain.InventorySummary
	}{
		{
			name: "lifecycle sum mismatch",
			resp: domain.InventorySummary{
				GeneratedAt: fixedNow,
				Lifecycle: domain.LifecycleSummary{
					TotalAgents:   5,
					ByTrustStatus: domain.TrustStatusCounts{Active: 2, Revoked: 1},
				},
				Connectivity:  domain.ConnectivitySummary{ByStatus: domain.ConnectivityStatusCounts{Online: 2}, OnlineRate: 1},
				Configuration: domain.ConfigurationSummary{ByState: domain.ConfigStateCounts{Converged: 2}},
			},
		},
		{
			name: "online_rate mismatch",
			resp: domain.InventorySummary{
				GeneratedAt: fixedNow,
				Lifecycle: domain.LifecycleSummary{
					TotalAgents:   3,
					ByTrustStatus: domain.TrustStatusCounts{Active: 3},
				},
				Connectivity:  domain.ConnectivitySummary{ByStatus: domain.ConnectivityStatusCounts{Online: 1, Offline: 2}, OnlineRate: 0.5},
				Configuration: domain.ConfigurationSummary{ByState: domain.ConfigStateCounts{Converged: 3}},
			},
		},
		{
			name: "stale_24h exceeds offline",
			resp: domain.InventorySummary{
				GeneratedAt: fixedNow,
				Lifecycle: domain.LifecycleSummary{
					TotalAgents:   2,
					ByTrustStatus: domain.TrustStatusCounts{Active: 2},
				},
				Connectivity:  domain.ConnectivitySummary{ByStatus: domain.ConnectivityStatusCounts{Online: 1, Offline: 1}, OnlineRate: 0.5, Stale24h: 2},
				Configuration: domain.ConfigurationSummary{ByState: domain.ConfigStateCounts{Converged: 2}},
			},
		},
	} {
		uc := GetInventorySummaryUseCase{
			Reader: &stubSummaryReader{resp: tc.resp},
			Clock:  func() time.Time { return fixedNow },
		}
		if _, err := uc.Execute(context.Background()); !errors.Is(err, domain.ErrEnrollmentConflict) {
			t.Fatalf("%s: expected ErrEnrollmentConflict, got %v", tc.name, err)
		}
	}
}

func TestGetInventorySummaryUseCase_ErrorPaths(t *testing.T) {
	if _, err := (GetInventorySummaryUseCase{}).Execute(context.Background()); !errors.Is(err, domain.ErrEnrollmentUnavailable) {
		t.Fatalf("expected ErrEnrollmentUnavailable when reader is nil, got %v", err)
	}
	uc := GetInventorySummaryUseCase{
		Reader: &stubSummaryReader{err: domain.ErrEnrollmentUnavailable},
	}
	if _, err := uc.Execute(context.Background()); !errors.Is(err, domain.ErrEnrollmentUnavailable) {
		t.Fatalf("expected reader error propagation, got %v", err)
	}
}
