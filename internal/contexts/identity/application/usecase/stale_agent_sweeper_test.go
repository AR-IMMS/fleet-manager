package usecase

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

type stubStaleStore struct {
	cutoff  time.Time
	exclude []string
	marked  []domain.StaleAgentRecord
}

func (s *stubStaleStore) MarkStaleAgents(_ context.Context, cutoff, _ time.Time, exclude []string, _ int) ([]domain.StaleAgentRecord, error) {
	s.cutoff = cutoff
	s.exclude = slices.Clone(exclude)
	return s.marked, nil
}

func TestStaleAgentSweeperRespectsLeaderAndLiveSessions(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	store := &stubStaleStore{
		marked: []domain.StaleAgentRecord{
			{AgentID: "agent-silent", StaleSince: now},
		},
	}
	var emitted []string

	// Non-leader must skip sweeping.
	nonLeader := StaleAgentSweeperUseCase{
		Store:    store,
		IsLeader: func() bool { return false },
		OnStale:  func(_ context.Context, r domain.StaleAgentRecord) { emitted = append(emitted, r.AgentID) },
		Now:      func() time.Time { return now },
	}
	if n, err := nonLeader.SweepOnce(context.Background()); err != nil || n != 0 || len(emitted) != 0 {
		t.Fatalf("expected non-leader skip, got n=%d err=%v emitted=%v", n, err, emitted)
	}

	// Leader sweeps with cutoff = now - 24h and excludes live agents.
	leader := StaleAgentSweeperUseCase{
		Store:       store,
		LiveAgentID: func() []string { return []string{"agent-live-1"} },
		Threshold:   24 * time.Hour,
		IsLeader:    func() bool { return true },
		OnStale:     func(_ context.Context, r domain.StaleAgentRecord) { emitted = append(emitted, r.AgentID) },
		Now:         func() time.Time { return now },
	}
	n, err := leader.SweepOnce(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("expected 1 stale agent marked, got n=%d err=%v", n, err)
	}
	if !store.cutoff.Equal(now.Add(-24 * time.Hour)) {
		t.Fatalf("unexpected cutoff: %s", store.cutoff)
	}
	if len(store.exclude) != 1 || store.exclude[0] != "agent-live-1" {
		t.Fatalf("expected live agent excluded, got %v", store.exclude)
	}
	if len(emitted) != 1 || emitted[0] != "agent-silent" {
		t.Fatalf("expected OnStale emitted for agent-silent, got %v", emitted)
	}
}
