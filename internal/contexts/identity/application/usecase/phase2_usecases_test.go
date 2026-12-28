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
