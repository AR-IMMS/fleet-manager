package session

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

type recordingHealthObserver struct {
	mu     sync.Mutex
	events []port.HealthReportEvent
}

func (o *recordingHealthObserver) OnHealthReported(_ context.Context, event port.HealthReportEvent) {
	o.mu.Lock()
	o.events = append(o.events, event)
	o.mu.Unlock()
}

func TestSendRestartCommandCapabilityAndHealthObserver(t *testing.T) {
	t.Parallel()

	agentID, _ := domain.ParseAgentID("00000000-0000-4000-8000-000000000101")
	p, err := domain.NewPrincipal(agentID.String(), "00000000-0000-4000-8000-000000000102", "cred-1")
	if err != nil {
		t.Fatal(err)
	}

	reg := NewRegistry()
	obs := &recordingHealthObserver{}
	reg.SetHealthObserver(obs)

	if _, err := reg.SendRestartCommand(context.Background(), agentID); !errors.Is(err, ErrAgentOffline) {
		t.Fatalf("expected ErrAgentOffline before accept, got %v", err)
	}

	lease := reg.Open(p, func() {})
	if lease == nil {
		t.Fatal("expected open lease")
	}
	now := time.Now().UTC()
	if !reg.Accept(lease, now) {
		t.Fatal("expected accept")
	}
	var cmdCalls int
	reg.BindCommandSender(lease, func(context.Context) error {
		cmdCalls++
		return nil
	})

	// Report health WITHOUT AcceptsRestartCommand capability -> rejected.
	healthy := true
	reg.ObserveReportContext(context.Background(), lease, Report{
		Sequence:     1,
		Capabilities: ReportsHealth | ReportsHeartbeat,
		Healthy:      &healthy,
		HealthDetail: &domain.ComponentHealthSummary{
			Healthy:           true,
			StartTimeUnixNano: 11111,
			Status:            "OK",
		},
	}, now.Add(time.Second))

	if _, err := reg.SendRestartCommand(context.Background(), agentID); !errors.Is(err, port.ErrRestartCommandUnsupported) {
		t.Fatalf("expected ErrRestartCommandUnsupported, got %v", err)
	}
	if cmdCalls != 0 {
		t.Fatalf("expected 0 command dispatches, got %d", cmdCalls)
	}

	// Advertise AcceptsRestartCommand + nested component health -> succeeds and returns previous start time.
	reg.ObserveReportContext(context.Background(), lease, Report{
		Sequence:     2,
		Capabilities: ReportsHealth | ReportsHeartbeat | AcceptsRestartCommand,
		Healthy:      &healthy,
		HealthDetail: &domain.ComponentHealthSummary{
			Healthy:           true,
			StartTimeUnixNano: 22222,
			Status:            "OK",
			Components: []domain.ComponentHealthEntry{
				{ComponentID: "otlp_http", Kind: "exporter", Pipeline: "traces", Status: "OK", Healthy: true},
			},
		},
	}, now.Add(2*time.Second))

	prevStart, err := reg.SendRestartCommand(context.Background(), agentID)
	if err != nil {
		t.Fatalf("SendRestartCommand failed: %v", err)
	}
	if prevStart != 22222 || cmdCalls != 1 {
		t.Fatalf("unexpected prevStart=%d cmdCalls=%d", prevStart, cmdCalls)
	}

	snap, live := reg.LiveHealth(agentID)
	if !live || !snap.RestartSupported || snap.StartTimeUnixNano != 22222 || len(snap.Components) != 1 {
		t.Fatalf("unexpected LiveHealth snapshot: live=%v %+v", live, snap)
	}

	obs.mu.Lock()
	eventCount := len(obs.events)
	obs.mu.Unlock()
	if eventCount != 2 {
		t.Fatalf("expected 2 HealthObserver notifications, got %d", eventCount)
	}
}
