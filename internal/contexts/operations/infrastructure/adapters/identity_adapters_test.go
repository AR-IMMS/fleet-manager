package adapters

import (
	"context"
	"errors"
	"testing"
	"time"

	identityport "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/session"
	identitydomain "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/domain"
)

type stubLiveRouter struct {
	restartStart uint64
	restartErr   error
	customResp   identityport.CustomMessageResponse
	customErr    error
}

func (s stubLiveRouter) PushRemoteConfig(context.Context, identitydomain.AgentID, string, []byte, []byte) error {
	return nil
}

func (s stubLiveRouter) SendCustomMessage(context.Context, identityport.CustomMessageRequest) (identityport.CustomMessageResponse, error) {
	return s.customResp, s.customErr
}

func (s stubLiveRouter) SendRestartCommand(context.Context, identitydomain.AgentID) (uint64, error) {
	return s.restartStart, s.restartErr
}

func (s stubLiveRouter) InvalidateEnrollment(context.Context, identitydomain.AgentID, string) error {
	return nil
}

type stubRuntimeReader struct {
	snap  identitydomain.AgentRuntimeSnapshot
	found bool
	err   error
}

func (s stubRuntimeReader) LoadAgentRuntime(context.Context, identitydomain.AgentID) (identitydomain.AgentRuntimeSnapshot, bool, error) {
	return s.snap, s.found, s.err
}

func (s stubRuntimeReader) ListActiveAgentRuntimes(context.Context) ([]identitydomain.AgentRuntimeSnapshot, error) {
	return nil, nil
}

func TestIdentityControlClientLiveHealthAndRestart(t *testing.T) {
	validID := "11111111-1111-4111-8111-111111111111"
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

	if _, ok := (IdentityControlClient{}).LiveHealth("not-a-uuid"); ok {
		t.Fatal("expected invalid UUID to return live=false")
	}

	client := IdentityControlClient{
		Reader: stubRuntimeReader{
			found: true,
			snap: identitydomain.AgentRuntimeSnapshot{
				Active:     true,
				LastSeenAt: now.Add(-5 * time.Second),
				Observation: identitydomain.Observation{
					Health:                 "HEALTHY",
					AdvertisedCapabilities: session.AcceptsRestartCommand,
					Description: identitydomain.Description{
						OS:             "linux",
						Architecture:   "amd64",
						ServiceVersion: "0.2.3",
					},
					HealthDetail: identitydomain.ComponentHealthSummary{
						StartTimeUnixNano: 999,
						Healthy:           true,
					},
				},
			},
		},
		Now: func() time.Time { return now },
	}
	health, live := client.LiveHealth(validID)
	if !live || !health.Live || !health.Healthy || !health.RestartSupported || health.StartTimeUnixNano != 999 {
		t.Fatalf("unexpected LiveHealth result: %+v, live=%v", health, live)
	}

	if _, err := (IdentityControlClient{}).SendRestartCommand(context.Background(), validID); !errors.Is(err, domain.ErrAgentOffline) {
		t.Fatalf("expected ErrAgentOffline when router/registry nil, got %v", err)
	}
	if _, err := (IdentityControlClient{Router: stubLiveRouter{}}).SendRestartCommand(context.Background(), "bad-id"); !errors.Is(err, domain.ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for bad UUID, got %v", err)
	}
	if _, err := (IdentityControlClient{Router: stubLiveRouter{restartErr: identityport.ErrRestartCommandUnsupported}}).SendRestartCommand(context.Background(), validID); !errors.Is(err, domain.ErrRestartUnsupported) {
		t.Fatalf("expected ErrRestartUnsupported, got %v", err)
	}
	start, err := (IdentityControlClient{Router: stubLiveRouter{restartStart: 4242}}).SendRestartCommand(context.Background(), validID)
	if err != nil || start != 4242 {
		t.Fatalf("expected start=4242 err=nil, got %d, %v", start, err)
	}
}

func TestIdentityCustomMessageClient(t *testing.T) {
	validID := "11111111-1111-4111-8111-111111111111"

	if _, err := (IdentityCustomMessageClient{}).SendCustomMessage(context.Background(), validID, "cap", "req", "corr", nil); !errors.Is(err, domain.ErrPreviewUnavailable) {
		t.Fatalf("expected ErrPreviewUnavailable, got %v", err)
	}
	if _, err := (IdentityCustomMessageClient{Router: stubLiveRouter{}}).SendCustomMessage(context.Background(), "bad", "cap", "req", "corr", nil); !errors.Is(err, domain.ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest, got %v", err)
	}
	if _, err := (IdentityCustomMessageClient{Router: stubLiveRouter{customErr: identityport.ErrCustomMessageTimeout}}).SendCustomMessage(context.Background(), validID, "cap", "req", "corr", nil); !errors.Is(err, domain.ErrSnapshotTimeout) {
		t.Fatalf("expected ErrSnapshotTimeout, got %v", err)
	}
	data, err := (IdentityCustomMessageClient{Router: stubLiveRouter{customResp: identityport.CustomMessageResponse{Data: []byte(`{"ok":true}`)}}}).SendCustomMessage(context.Background(), validID, "cap", "req", "corr", []byte(`{}`))
	if err != nil || string(data) != `{"ok":true}` {
		t.Fatalf("unexpected custom message response: %q, %v", string(data), err)
	}
}
