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
		GeneratedAt:                     fixedNow,
		TotalAgents:                     4,
		ActiveNodes:                     2,
		OnlineActiveAgents:              1,
		OfflineActiveAgents:             1,
		UnknownConnectivityActiveAgents: 0,
		StaleAgents24h:                  0,
		RecentlyEnrolled24h:             3,
		ByStatus:                        domain.TrustStatusCounts{Active: 2, Revoked: 1, Unknown: 1},
		ByConfigState:                   domain.ConfigStateCounts{Effective: 1, Unassigned: 1},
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
	uc := GetInventorySummaryUseCase{
		Reader: &stubSummaryReader{
			resp: domain.InventorySummary{
				GeneratedAt:   fixedNow,
				TotalAgents:   5,
				ByStatus:      domain.TrustStatusCounts{Active: 2, Revoked: 1, Unknown: 1}, // sums to 4 != 5
				ByConfigState: domain.ConfigStateCounts{Effective: 2},
			},
		},
		Clock: func() time.Time { return fixedNow },
	}
	if _, err := uc.Execute(context.Background()); !errors.Is(err, domain.ErrEnrollmentConflict) {
		t.Fatalf("expected ErrEnrollmentConflict on broken invariant, got %v", err)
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
