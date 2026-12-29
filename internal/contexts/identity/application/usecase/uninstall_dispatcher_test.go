package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
)

type stubUninstallEventStore struct {
	pending   []port.UninstallEventRecord
	published []string
}

func (s *stubUninstallEventStore) ListUnpublishedUninstalls(context.Context, int) ([]port.UninstallEventRecord, error) {
	return s.pending, nil
}

func (s *stubUninstallEventStore) MarkUninstallEventPublished(_ context.Context, enrollmentID string, _ time.Time) error {
	s.published = append(s.published, enrollmentID)
	var remaining []port.UninstallEventRecord
	for _, r := range s.pending {
		if r.EnrollmentID != enrollmentID {
			remaining = append(remaining, r)
		}
	}
	s.pending = remaining
	return nil
}

type stubUninstallPublisher struct {
	failFirst bool
	calls     int
	events    []port.UninstallEventRecord
}

func (p *stubUninstallPublisher) PublishAgentUninstalled(_ context.Context, evt port.UninstallEventRecord) error {
	p.calls++
	if p.failFirst && p.calls == 1 {
		return errors.New("nats unavailable")
	}
	p.events = append(p.events, evt)
	return nil
}

func TestUninstallEventSweeper_RetriesAndMarksPublished(t *testing.T) {
	store := &stubUninstallEventStore{
		pending: []port.UninstallEventRecord{
			{EnrollmentID: "enr-1", AgentID: "agent-1", NodeID: "node-1", Reason: "AGENT_UNINSTALLED", Purge: true},
		},
	}
	pub := &stubUninstallPublisher{failFirst: true}
	sweeper := UninstallEventSweeper{
		Store:     store,
		Publisher: pub,
		IsLeader:  func() bool { return true },
	}

	if got := sweeper.SweepOnce(context.Background()); got != 0 || len(store.published) != 0 {
		t.Fatalf("first sweep should leave record unpublished on error: got=%d published=%v", got, store.published)
	}
	if got := sweeper.SweepOnce(context.Background()); got != 1 || len(store.published) != 1 || store.published[0] != "enr-1" {
		t.Fatalf("second sweep should publish and mark published: got=%d published=%v", got, store.published)
	}
}

func TestUninstallEventSweeper_SkipsWhenNotLeader(t *testing.T) {
	store := &stubUninstallEventStore{
		pending: []port.UninstallEventRecord{{EnrollmentID: "enr-2", AgentID: "agent-2"}},
	}
	pub := &stubUninstallPublisher{}
	sweeper := UninstallEventSweeper{
		Store:     store,
		Publisher: pub,
		IsLeader:  func() bool { return false },
	}
	if got := sweeper.SweepOnce(context.Background()); got != 0 || pub.calls != 0 {
		t.Fatalf("follower must not sweep: got=%d calls=%d", got, pub.calls)
	}
}
