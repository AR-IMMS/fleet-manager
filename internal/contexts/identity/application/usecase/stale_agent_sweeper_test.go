package usecase

import (
	"context"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

type stubStaleStore struct {
	cutoff time.Time
	isLive func(context.Context, string) bool
	marked []domain.StaleAgentRecord
}

func (s *stubStaleStore) MarkStaleAgents(ctx context.Context, cutoff, _ time.Time, isLive func(context.Context, string) bool, _ int) ([]domain.StaleAgentRecord, error) {
	s.cutoff = cutoff
	s.isLive = isLive
	var out []domain.StaleAgentRecord
	for _, m := range s.marked {
		if isLive != nil && isLive(ctx, m.AgentID) {
			continue
		}
		out = append(out, m)
	}
	return out, nil
}

func TestStaleAgentSweeperRespectsLeaderAndLiveSessions(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	store := &stubStaleStore{
		marked: []domain.StaleAgentRecord{
			{AgentID: "agent-live-remote", StaleSince: now},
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

	// Leader sweeps with cutoff = now - 24h and skips live agents reported across replicas.
	leader := StaleAgentSweeperUseCase{
		Store:       store,
		IsAgentLive: func(_ context.Context, id string) bool { return id == "agent-live-remote" },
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
	if len(emitted) != 1 || emitted[0] != "agent-silent" {
		t.Fatalf("expected OnStale emitted only for agent-silent, got %v", emitted)
	}
}
