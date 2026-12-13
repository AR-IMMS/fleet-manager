package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

type stubEventStore struct {
	events []domain.EnrollmentCompleted
	marked map[string]time.Time
}

func (s *stubEventStore) ListUnpublishedEnrollments(_ context.Context, _ int) ([]domain.EnrollmentCompleted, error) {
	var out []domain.EnrollmentCompleted
	for _, ev := range s.events {
		if _, ok := s.marked[ev.Data.FleetBindingID]; !ok {
			out = append(out, ev)
		}
	}
	return out, nil
}

func (s *stubEventStore) MarkEnrollmentEventPublished(_ context.Context, enrollmentID string, publishedAt time.Time) error {
	if s.marked == nil {
		s.marked = make(map[string]time.Time)
	}
	s.marked[enrollmentID] = publishedAt
	return nil
}

type stubEventPublisher struct {
	failFirst int
	calls     int
}

func (p *stubEventPublisher) Publish(_ context.Context, _ domain.EnrollmentCompleted) error {
	p.calls++
	if p.calls <= p.failFirst {
		return errors.New("nats unavailable")
	}
	return nil
}

func TestEnrollmentEventSweeper_RetriesAndMarksPublished(t *testing.T) {
	store := &stubEventStore{
		events: []domain.EnrollmentCompleted{
			{
				EventID:       "enrollment:inv-1",
				EventType:     "fleet.enrollment.completed",
				SchemaVersion: 2,
				Data: domain.EnrollmentCompletedData{
					OperationID:    "inv-1",
					InvitationID:   "inv-1",
					InstallationID: "agent-1",
					NodeID:         "node-1",
					FleetBindingID: "enroll-1",
				},
			},
		},
	}
	pub := &stubEventPublisher{failFirst: 1}
	fixed := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	sweeper := EnrollmentEventSweeper{
		Store:     store,
		Publisher: pub,
		Now:       func() time.Time { return fixed },
	}

	if got := sweeper.SweepOnce(context.Background()); got != 0 {
		t.Fatalf("expected 0 published on transient failure, got %d", got)
	}
	if _, ok := store.marked["enroll-1"]; ok {
		t.Fatal("failed publish must not mark event_published_at")
	}

	if got := sweeper.SweepOnce(context.Background()); got != 1 {
		t.Fatalf("expected 1 published on retry, got %d", got)
	}
	if store.marked["enroll-1"] != fixed {
		t.Fatalf("expected published timestamp %v, got %v", fixed, store.marked["enroll-1"])
	}
	if got := sweeper.SweepOnce(context.Background()); got != 0 {
		t.Fatalf("expected 0 once already marked, got %d", got)
	}
}
