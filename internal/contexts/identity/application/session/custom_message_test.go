package session

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
)

func TestSendCustomMessageCorrelationTimeoutAndCapabilityChecks(t *testing.T) {
	r := NewRegistry()
	p := principal(t, "e1")
	now := time.Now().UTC()
	l := r.Open(p, func() {})

	// Offline rejects cleanly.
	_, err := r.SendCustomMessage(context.Background(), port.CustomMessageRequest{
		AgentID:       p.AgentID(),
		Capability:    "io.arimms.snapshot.v1",
		Type:          "capture_request",
		CorrelationID: "c1",
		Data:          []byte(`{"correlation_id":"c1"}`),
	})
	if !errors.Is(err, ErrAgentOffline) {
		t.Fatalf("expected ErrAgentOffline before accept, got %v", err)
	}

	r.BindCustomMessageSender(l, func(ctx context.Context, capability, msgType string, data []byte) error {
		go func() {
			time.Sleep(15 * time.Millisecond)
			r.DeliverCustomMessage(l, capability, "capture_response", []byte(`{"correlation_id":"c1","signal":"traces","items":[]}`))
		}()
		return nil
	})
	if !r.Accept(l, now) {
		t.Fatal("Accept failed")
	}

	// Unsupported capability rejects cleanly.
	_, err = r.SendCustomMessage(context.Background(), port.CustomMessageRequest{
		AgentID:       p.AgentID(),
		Capability:    "io.arimms.snapshot.v1",
		Type:          "capture_request",
		CorrelationID: "c1",
		Data:          []byte(`{"correlation_id":"c1"}`),
	})
	if !errors.Is(err, port.ErrCapabilityUnsupported) {
		t.Fatalf("expected ErrCapabilityUnsupported, got %v", err)
	}

	r.UpdateCustomCapabilities(l, []string{"io.arimms.snapshot.v1"})

	// Matched correlation ID succeeds.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	resp, err := r.SendCustomMessage(ctx, port.CustomMessageRequest{
		AgentID:       p.AgentID(),
		Capability:    "io.arimms.snapshot.v1",
		Type:          "capture_request",
		CorrelationID: "c1",
		Data:          []byte(`{"correlation_id":"c1"}`),
	})
	if err != nil || resp.Type != "capture_response" {
		t.Fatalf("expected correlated response, got %+v err=%v", resp, err)
	}

	// Payload too large fails cleanly.
	tooLarge := make([]byte, port.MaxCustomMessageBytes+1)
	if _, err := r.SendCustomMessage(context.Background(), port.CustomMessageRequest{
		AgentID:       p.AgentID(),
		Capability:    "io.arimms.snapshot.v1",
		Type:          "capture_request",
		CorrelationID: "c2",
		Data:          tooLarge,
	}); !errors.Is(err, port.ErrCustomMessagePayloadTooLarge) {
		t.Fatalf("expected ErrCustomMessagePayloadTooLarge, got %v", err)
	}

	// Unmatched response times out and cleans up waiter table.
	r.BindCustomMessageSender(l, func(context.Context, string, string, []byte) error { return nil })
	shortCtx, shortCancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer shortCancel()
	if _, err := r.SendCustomMessage(shortCtx, port.CustomMessageRequest{
		AgentID:       p.AgentID(),
		Capability:    "io.arimms.snapshot.v1",
		Type:          "capture_request",
		CorrelationID: "timeout-c",
		Data:          []byte(`{"correlation_id":"timeout-c"}`),
	}); !errors.Is(err, port.ErrCustomMessageTimeout) {
		t.Fatalf("expected ErrCustomMessageTimeout, got %v", err)
	}

	// Verify waiter cleanup by checking waiter map is empty.
	r.mu.Lock()
	remaining := len(r.customWaiters)
	r.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("expected 0 leaked waiters after timeout, got %d (%s)", remaining, fmt.Sprint(r.customWaiters))
	}
}
