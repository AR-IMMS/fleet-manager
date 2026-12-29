package usecase

import (
	"context"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

type stubRevokeStore struct {
	cmds []port.RevokeAgentCommand
}

func (s *stubRevokeStore) RevokeAgent(_ context.Context, cmd port.RevokeAgentCommand) error {
	s.cmds = append(s.cmds, cmd)
	return nil
}

type stubInvalidator struct{ count int }

func (s *stubInvalidator) InvalidateEnrollment(_ context.Context, _ domain.AgentID, _ string) error {
	s.count++
	return nil
}

type stubNodeLookup struct{ nodeID string }

func (s stubNodeLookup) FindNodeIDByEnrollment(context.Context, string) (string, error) {
	return s.nodeID, nil
}

type stubDiscoveryStore struct {
	saved domain.AgentDiscovery
	os    string
}

func (s *stubDiscoveryStore) SaveDiscovery(_ context.Context, _ domain.AgentID, d domain.AgentDiscovery) error {
	s.saved = d
	return nil
}
func (s *stubDiscoveryStore) LoadAgentOS(context.Context, domain.AgentID) (string, error) {
	return s.os, nil
}

type stubRecommender struct{}

func (stubRecommender) Recommend(_ context.Context, stacks []string, osPlatform string) ([]domain.RecommendedTemplate, error) {
	var out []domain.RecommendedTemplate
	for _, st := range stacks {
		if st == "mongodb" && osPlatform == "linux" {
			out = append(out, domain.RecommendedTemplate{
				TemplateID: "mongodb-metrics-otlp",
				Name:       "MongoDB Metrics",
				Stack:      "mongodb",
				Signal:     "metrics",
			})
		}
	}
	return out, nil
}

func TestSelfUninstallAgentUseCaseRevokesAndEmits(t *testing.T) {
	store := &stubRevokeStore{}
	inv := &stubInvalidator{}
	var emitted *SelfUninstallEvent
	uc := SelfUninstallAgentUseCase{
		Revoke:     RevokeAgentUseCase{Store: store, Router: inv},
		NodeLookup: stubNodeLookup{nodeID: "node-123"},
		OnUninstalled: func(_ context.Context, evt SelfUninstallEvent) {
			copyEvt := evt
			emitted = &copyEvt
		},
	}

	res, err := uc.Execute(context.Background(), SelfUninstallRequest{
		AgentID:      "11111111-1111-4111-8111-111111111111",
		EnrollmentID: "22222222-2222-4222-8222-222222222222",
		Purge:        true,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Status != "revoked" || res.NodeID != "node-123" || inv.count != 1 {
		t.Fatalf("unexpected result=%+v invalidations=%d", res, inv.count)
	}
	if emitted == nil || emitted.Reason != "AGENT_UNINSTALLED" || emitted.NodeID != "node-123" || !emitted.Purge {
		t.Fatalf("unexpected emitted event: %+v", emitted)
	}
}

func TestRecordDiscoveryUseCaseRecommendsAndEmits(t *testing.T) {
	store := &stubDiscoveryStore{os: "Linux"}
	var emittedCount int
	agentID, err := domain.ParseAgentID("11111111-1111-4111-8111-111111111111")
	if err != nil {
		t.Fatal(err)
	}
	uc := RecordDiscoveryUseCase{
		Store:       store,
		Recommender: stubRecommender{},
		OnUpdated: func(_ context.Context, _ domain.AgentID, d domain.AgentDiscovery) {
			emittedCount++
		},
		Now: func() time.Time { return time.Date(2026, 12, 29, 3, 0, 0, 0, time.UTC) },
	}

	res, err := uc.Execute(context.Background(), agentID, domain.AgentDiscovery{
		DockerAccess: "accessible",
		DetectedStacks: []domain.DetectedStack{
			{Stack: "mongodb", Supported: true, Source: "docker_container", Confidence: "high", Name: "mongo"},
			{Stack: "unknown", Supported: false, Source: "docker_container", Confidence: "high", Name: "traefik"},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.Recorded || res.SupportedCount != 1 || res.UnknownCount != 1 || emittedCount != 1 {
		t.Fatalf("unexpected result=%+v emitted=%d", res, emittedCount)
	}
	if len(res.RecommendedTemplates) != 1 || res.RecommendedTemplates[0].TemplateID != "mongodb-metrics-otlp" {
		t.Fatalf("unexpected recommendations: %+v", res.RecommendedTemplates)
	}
}

func TestSelfUninstallAgentUseCasePersistsOutboxAndHandlesPublishFailure(t *testing.T) {
	store := &stubRevokeStore{}
	outboxStore := &stubUninstallEventStore{}
	pub := &stubUninstallPublisher{failFirst: true}
	uc := SelfUninstallAgentUseCase{
		Revoke:      RevokeAgentUseCase{Store: store},
		NodeLookup:  stubNodeLookup{nodeID: "node-outbox"},
		OutboxStore: outboxStore,
		Publisher:   pub,
	}

	_, err := uc.Execute(context.Background(), SelfUninstallRequest{
		AgentID:      "11111111-1111-4111-8111-111111111111",
		EnrollmentID: "22222222-2222-4222-8222-222222222222",
		Purge:        true,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(store.cmds) != 1 || store.cmds[0].UninstallOutbox == nil || !store.cmds[0].UninstallOutbox.Purge {
		t.Fatalf("expected UninstallOutbox persisted in Revoke command, got %+v", store.cmds)
	}
	if len(outboxStore.published) != 0 {
		t.Fatalf("must not mark published when immediate publish fails: %v", outboxStore.published)
	}

	_, err = uc.Execute(context.Background(), SelfUninstallRequest{
		AgentID:      "11111111-1111-4111-8111-111111111111",
		EnrollmentID: "33333333-3333-4333-8333-333333333333",
		Purge:        false,
	})
	if err != nil {
		t.Fatalf("unexpected second error: %v", err)
	}
	if len(outboxStore.published) != 1 || outboxStore.published[0] != "33333333-3333-4333-8333-333333333333" {
		t.Fatalf("expected immediate publish to mark outbox published, got %v", outboxStore.published)
	}
}

type capturingRecommender struct {
	lastOS string
}

func (c *capturingRecommender) Recommend(_ context.Context, _ []string, osPlatform string) ([]domain.RecommendedTemplate, error) {
	c.lastOS = osPlatform
	return nil, nil
}

func TestRecordDiscoveryUseCasePrefersReportedOSAndDoesNotDefaultToLinux(t *testing.T) {
	agentID, err := domain.ParseAgentID("11111111-1111-4111-8111-111111111111")
	if err != nil {
		t.Fatal(err)
	}
	rec := &capturingRecommender{}
	uc := RecordDiscoveryUseCase{
		Store:       &stubDiscoveryStore{os: ""},
		Recommender: rec,
	}

	if _, err := uc.Execute(context.Background(), agentID, domain.AgentDiscovery{
		OS:           "windows",
		DockerAccess: "unavailable",
		DetectedStacks: []domain.DetectedStack{
			{Stack: "host", Supported: true, Source: "host_baseline", Confidence: "high"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if rec.lastOS != "windows" {
		t.Fatalf("got osPlatform=%q, want windows", rec.lastOS)
	}

	if _, err := uc.Execute(context.Background(), agentID, domain.AgentDiscovery{
		DockerAccess: "unavailable",
		DetectedStacks: []domain.DetectedStack{
			{Stack: "host", Supported: true, Source: "host_baseline", Confidence: "high"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if rec.lastOS != "" {
		t.Fatalf("expected empty osPlatform when unknown, got %q", rec.lastOS)
	}
}
