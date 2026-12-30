package nats

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	platformnats "github.com/AR-IMMS/fleet-manager/internal/platform/nats"
	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"
)

type stubRevokeExecutor struct {
	mu   sync.Mutex
	cmds []port.RevokeAgentCommand
	err  error
}

func (s *stubRevokeExecutor) Execute(_ context.Context, cmd port.RevokeAgentCommand) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	s.cmds = append(s.cmds, cmd)
	return nil
}

func TestRevocationConsumer_ParseAndOutcomes(t *testing.T) {
	c := NewRevocationConsumer(nil, &stubRevokeExecutor{}, nil)

	// Core outbox nested envelope with nullable agent_id/enrollment_id.
	rawNested := []byte(`{"event_id":"e1","payload":{"agent_id":null,"enrollment_id":null,"node_id":"node-1","reason":"ASSET_RETIRED"}}`)
	if got := c.handleMessage(context.Background(), rawNested); got != outcomeAck {
		t.Fatalf("expected outcomeAck for nested outbox payload, got %v", got)
	}

	// Malformed JSON -> Term.
	if got := c.handleMessage(context.Background(), []byte(`{bad`)); got != outcomeTerm {
		t.Fatalf("expected outcomeTerm for bad json, got %v", got)
	}

	// Permanent domain validation error -> Term.
	cConflict := NewRevocationConsumer(nil, &stubRevokeExecutor{err: domain.ErrEnrollmentConflict}, nil)
	if got := cConflict.handleMessage(context.Background(), []byte(`{"node_id":"node-1"}`)); got != outcomeTerm {
		t.Fatalf("expected outcomeTerm for ErrEnrollmentConflict, got %v", got)
	}

	// Transient store error -> Nak.
	cTransient := NewRevocationConsumer(nil, &stubRevokeExecutor{err: errors.New("mongo timeout")}, nil)
	if got := cTransient.handleMessage(context.Background(), []byte(`{"node_id":"node-1"}`)); got != outcomeNak {
		t.Fatalf("expected outcomeNak for transient error, got %v", got)
	}
}

func TestRevocationConsumer_LiveNATS(t *testing.T) {
	url := os.Getenv("FLEET_NATS_URL")
	if url == "" {
		t.Skip("set FLEET_NATS_URL to run live NATS RevocationConsumer test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	client, err := platformnats.Connect(ctx, platformnats.Options{URL: url, Name: "revoke-cons-test"})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer func() { _ = client.Close(context.Background()) }()

	exec := &stubRevokeExecutor{}
	testDurable := "fleet-manager-revocation-test-" + uuid.NewString()[:8]
	cons := NewRevocationConsumer(client.JetStream(), exec, nil).WithDurableName(testDurable)
	if err := cons.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() {
		_ = cons.Stop(context.Background())
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cleanupCancel()
		_ = client.JetStream().DeleteConsumer(cleanupCtx, platformnats.StreamEvents, testDurable)
	}()

	agentID := uuid.NewString()
	enrollID := uuid.NewString()
	payload, _ := json.Marshal(map[string]any{
		"event_id":   "rev-" + uuid.NewString(),
		"event_type": "agent-management.fleet.agent.revoked",
		"payload": map[string]any{
			"agent_id":      agentID,
			"enrollment_id": enrollID,
			"node_id":       "node-revoke-test",
			"reason":        "MANUAL_UNLINK",
		},
	})
	if _, err := client.JetStream().Publish(ctx, platformnats.SubjectAgentRevoked, payload, jetstream.WithMsgID("rev-"+enrollID)); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		exec.mu.Lock()
		n := len(exec.cmds)
		exec.mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	exec.mu.Lock()
	defer exec.mu.Unlock()
	if len(exec.cmds) == 0 {
		t.Fatal("expected RevocationConsumer to execute command")
	}
	last := exec.cmds[len(exec.cmds)-1]
	if last.AgentID != agentID || last.EnrollmentID != enrollID || last.Reason != "MANUAL_UNLINK" {
		t.Fatalf("unexpected revoked command: %+v", last)
	}
}
