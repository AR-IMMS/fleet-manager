package grpc

import (
	"context"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/session"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	fleetidentityv1 "github.com/AR-IMMS/fleet-manager/internal/gen/fleet/identity/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestRuntimeHandlerLiveAndCompatibility(t *testing.T) {
	t.Parallel()

	agentID, err := domain.ParseAgentID("11111111-1111-4111-8111-111111111111")
	if err != nil {
		t.Fatal(err)
	}
	reg := session.NewRegistry()
	now := time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)
	h := NewRuntimeHandler(reg)
	h.now = func() time.Time { return now }

	// Offline agent returns live=false and RUNTIME_NOT_ELIGIBLE.
	rtOff, err := h.GetAgentRuntime(context.Background(), &fleetidentityv1.GetAgentRuntimeRequest{AgentId: agentID.String()})
	if err != nil || rtOff.GetLive() {
		t.Fatalf("expected live=false when offline, got rt=%+v err=%v", rtOff, err)
	}
	compatOff, err := h.CheckCompatibility(context.Background(), &fleetidentityv1.CheckCompatibilityRequest{
		AgentId:            agentID.String(),
		RequiredComponents: []*fleetidentityv1.RuntimeComponentRef{{Kind: "receiver", Type: "otlp"}},
	})
	if err != nil || compatOff.GetCompatible() || compatOff.GetReason() != "RUNTIME_NOT_ELIGIBLE" {
		t.Fatalf("expected RUNTIME_NOT_ELIGIBLE offline, got %+v err=%v", compatOff, err)
	}

	// Bring online with Linux + AvailableComponents.
	p, err := domain.NewPrincipal(agentID.String(), "enroll-1", "cred-1")
	if err != nil {
		t.Fatal(err)
	}
	lease := reg.Open(p, func() {})
	if !reg.Accept(lease, now) {
		t.Fatal("failed to accept lease")
	}
	accepted, _ := reg.Observe(lease, session.Report{
		Sequence:     1,
		Capabilities: session.AcceptsRemoteConfig | session.ReportsAvailableComponents | session.ReportsHealth,
		Description: &session.Description{
			OS:             "linux",
			Env:            "prod",
			ServiceName:    "ar-imms-otelcol",
			ServiceVersion: "0.1.0",
			HostTags:       map[string]string{"tier": "edge"},
		},
		Components: &domain.ComponentInventory{
			Hash:     "abc123",
			Complete: true,
			Items:    []domain.ComponentRef{{Kind: "receiver", Type: "otlp"}, {Kind: "exporter", Type: "otlphttp"}},
		},
	}, now)
	if !accepted {
		t.Fatal("expected report accepted")
	}

	rtOn, err := h.GetAgentRuntime(context.Background(), &fleetidentityv1.GetAgentRuntimeRequest{AgentId: agentID.String()})
	if err != nil {
		t.Fatalf("GetAgentRuntime online failed: %v", err)
	}
	if !rtOn.GetLive() || rtOn.GetOs() != "linux" || rtOn.GetEnv() != "prod" || len(rtOn.GetAvailableComponents().GetItems()) != 2 {
		t.Fatalf("unexpected online runtime response: %+v", rtOn)
	}

	compatOK, err := h.CheckCompatibility(context.Background(), &fleetidentityv1.CheckCompatibilityRequest{
		AgentId:            agentID.String(),
		RequiredComponents: []*fleetidentityv1.RuntimeComponentRef{{Kind: "receiver", Type: "otlp"}},
	})
	if err != nil || !compatOK.GetCompatible() || compatOK.GetReason() != "COMPATIBLE" {
		t.Fatalf("expected COMPATIBLE, got %+v err=%v", compatOK, err)
	}

	compatMissing, err := h.CheckCompatibility(context.Background(), &fleetidentityv1.CheckCompatibilityRequest{
		AgentId:            agentID.String(),
		RequiredComponents: []*fleetidentityv1.RuntimeComponentRef{{Kind: "processor", Type: "transform"}},
	})
	if err != nil || compatMissing.GetCompatible() || compatMissing.GetReason() != "MISSING_COMPONENTS" || len(compatMissing.GetMissing()) != 1 {
		t.Fatalf("expected MISSING_COMPONENTS, got %+v err=%v", compatMissing, err)
	}

	// Reject invalid kind with InvalidArgument.
	_, err = h.CheckCompatibility(context.Background(), &fleetidentityv1.CheckCompatibilityRequest{
		AgentId:            agentID.String(),
		RequiredComponents: []*fleetidentityv1.RuntimeComponentRef{{Kind: "invalid", Type: "foo"}},
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("expected InvalidArgument, got %v", err)
	}
}

type stubRuntimeReader struct {
	snaps map[domain.AgentID]domain.AgentRuntimeSnapshot
}

func (s *stubRuntimeReader) LoadAgentRuntime(_ context.Context, id domain.AgentID) (domain.AgentRuntimeSnapshot, bool, error) {
	snap, ok := s.snaps[id]
	return snap, ok, nil
}

func (s *stubRuntimeReader) ListActiveAgentRuntimes(_ context.Context) ([]domain.AgentRuntimeSnapshot, error) {
	out := make([]domain.AgentRuntimeSnapshot, 0, len(s.snaps))
	for _, snap := range s.snaps {
		if snap.Active {
			out = append(out, snap)
		}
	}
	return out, nil
}

func TestRuntimeHandlerWithPersistedReaderOfflineAndOnline(t *testing.T) {
	t.Parallel()

	agentID, err := domain.ParseAgentID("22222222-2222-4222-8222-222222222222")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)
	reader := &stubRuntimeReader{
		snaps: map[domain.AgentID]domain.AgentRuntimeSnapshot{
			agentID: {
				AgentID:      agentID,
				EnrollmentID: "enroll-persisted",
				Active:       true,
				LastSeenAt:   now.Add(-2 * time.Minute), // >= 90s => OFFLINE
				Observation: domain.Observation{
					AdvertisedCapabilities: session.AcceptsRemoteConfig | session.ReportsAvailableComponents,
					Description: domain.Description{
						OS:             "linux",
						Env:            "staging",
						ServiceName:    "ar-imms-otelcol",
						ServiceVersion: "0.2.0",
						HostTags:       map[string]string{"rack": "r1"},
					},
					Components: domain.ComponentInventory{
						Hash:     "h1",
						Complete: true,
						Items:    []domain.ComponentRef{{Kind: "receiver", Type: "otlp"}},
					},
				},
			},
		},
	}

	h := NewRuntimeHandlerWithReader(nil, reader)
	h.now = func() time.Time { return now }

	// Offline agent still returns persisted metadata/components, with live=false.
	rt, err := h.GetAgentRuntime(context.Background(), &fleetidentityv1.GetAgentRuntimeRequest{AgentId: agentID.String()})
	if err != nil {
		t.Fatalf("GetAgentRuntime offline failed: %v", err)
	}
	if rt.GetLive() || rt.GetOs() != "linux" || rt.GetEnv() != "staging" || rt.GetHostTags()["rack"] != "r1" || len(rt.GetAvailableComponents().GetItems()) != 1 {
		t.Fatalf("expected persisted metadata when offline, got %+v", rt)
	}

	// Bring within < 90s => live=true and compatibility succeeds.
	snap := reader.snaps[agentID]
	snap.LastSeenAt = now.Add(-30 * time.Second)
	reader.snaps[agentID] = snap

	rtOn, err := h.GetAgentRuntime(context.Background(), &fleetidentityv1.GetAgentRuntimeRequest{AgentId: agentID.String()})
	if err != nil || !rtOn.GetLive() {
		t.Fatalf("expected live=true within 90s, got rt=%+v err=%v", rtOn, err)
	}
	compat, err := h.CheckCompatibility(context.Background(), &fleetidentityv1.CheckCompatibilityRequest{
		AgentId:            agentID.String(),
		RequiredComponents: []*fleetidentityv1.RuntimeComponentRef{{Kind: "receiver", Type: "otlp"}},
	})
	if err != nil || !compat.GetCompatible() || compat.GetReason() != "COMPATIBLE" {
		t.Fatalf("expected COMPATIBLE from persisted reader, got %+v err=%v", compat, err)
	}

	// Required env vars missing -> MISSING_ENV_VARS; present -> COMPATIBLE.
	compatMissingEnv, err := h.CheckCompatibility(context.Background(), &fleetidentityv1.CheckCompatibilityRequest{
		AgentId:            agentID.String(),
		RequiredComponents: []*fleetidentityv1.RuntimeComponentRef{{Kind: "receiver", Type: "otlp"}},
		RequiredEnvVars:    []string{"REDIS_PASSWORD", "OTEL_GATEWAY_ENDPOINT"},
	})
	if err != nil || compatMissingEnv.GetCompatible() || compatMissingEnv.GetReason() != "MISSING_ENV_VARS" ||
		len(compatMissingEnv.GetMissingEnvVars()) != 1 || compatMissingEnv.GetMissingEnvVars()[0] != "REDIS_PASSWORD" {
		t.Fatalf("expected MISSING_ENV_VARS=[REDIS_PASSWORD], got %+v err=%v", compatMissingEnv, err)
	}

	snap.Observation.Description.ConfiguredEnvKeys = []string{"REDIS_PASSWORD"}
	reader.snaps[agentID] = snap
	rtWithEnv, err := h.GetAgentRuntime(context.Background(), &fleetidentityv1.GetAgentRuntimeRequest{AgentId: agentID.String()})
	if err != nil || len(rtWithEnv.GetConfiguredEnvKeys()) != 1 || rtWithEnv.GetConfiguredEnvKeys()[0] != "REDIS_PASSWORD" {
		t.Fatalf("expected configured_env_keys=[REDIS_PASSWORD], got %+v err=%v", rtWithEnv, err)
	}
	compatEnvOK, err := h.CheckCompatibility(context.Background(), &fleetidentityv1.CheckCompatibilityRequest{
		AgentId:            agentID.String(),
		RequiredComponents: []*fleetidentityv1.RuntimeComponentRef{{Kind: "receiver", Type: "otlp"}},
		RequiredEnvVars:    []string{"REDIS_PASSWORD"},
	})
	if err != nil || !compatEnvOK.GetCompatible() || compatEnvOK.GetReason() != "COMPATIBLE" {
		t.Fatalf("expected COMPATIBLE when env key configured, got %+v err=%v", compatEnvOK, err)
	}
}
