package usecase

import (
	"context"
	"errors"
	"testing"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

type revokeStoreFunc func(context.Context, port.RevokeAgentCommand) error

func (f revokeStoreFunc) RevokeAgent(ctx context.Context, c port.RevokeAgentCommand) error {
	return f(ctx, c)
}

type sessionInvalidatorFunc func(context.Context, domain.AgentID, string) error

func (f sessionInvalidatorFunc) InvalidateEnrollment(ctx context.Context, id domain.AgentID, enrollment string) error {
	return f(ctx, id, enrollment)
}

func TestRevokeAgentValidationAndOrdering(t *testing.T) {
	ctx := context.Background()
	const (
		validAgent      = "bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5"
		validEnrollment = "85af335b-c08d-434e-b585-d979bccd0715"
	)

	storeCalls := 0
	invalidatorCalls := 0
	dbCommitted := false

	uc := RevokeAgentUseCase{
		Store: revokeStoreFunc(func(_ context.Context, cmd port.RevokeAgentCommand) error {
			storeCalls++
			dbCommitted = true
			return nil
		}),
		Router: sessionInvalidatorFunc(func(_ context.Context, id domain.AgentID, enrollmentID string) error {
			if !dbCommitted {
				t.Fatal("InvalidateEnrollment must run only after Store.RevokeAgent commits")
			}
			if id.String() != validAgent || enrollmentID != validEnrollment {
				t.Fatalf("unexpected invalidation target: %s %s", id, enrollmentID)
			}
			invalidatorCalls++
			return nil
		}),
	}

	// Reject malformed inputs without delegating to store.
	for _, bad := range []port.RevokeAgentCommand{
		{},
		{AgentID: validAgent},
		{EnrollmentID: validEnrollment},
		{NodeID: " node-1"},
		{AgentID: "not-a-uuid", EnrollmentID: validEnrollment},
		{AgentID: validAgent, EnrollmentID: "not-a-uuid"},
		{AgentID: validAgent, EnrollmentID: validEnrollment, NodeID: " bad"},
		{NodeID: "node-1", Reason: " bad"},
	} {
		if err := uc.Execute(ctx, bad); !errors.Is(err, domain.ErrEnrollmentConflict) {
			t.Fatalf("invalid command %+v: got %v, want ErrEnrollmentConflict", bad, err)
		}
	}
	if storeCalls != 0 || invalidatorCalls != 0 {
		t.Fatalf("invalid commands must not delegate: store=%d router=%d", storeCalls, invalidatorCalls)
	}

	// Nil store -> unavailable.
	if err := (RevokeAgentUseCase{}).Execute(ctx, port.RevokeAgentCommand{NodeID: "node-1"}); !errors.Is(err, domain.ErrEnrollmentUnavailable) {
		t.Fatalf("nil store: got %v, want ErrEnrollmentUnavailable", err)
	}

	// Happy path: enrolled agent revokes DB first, then closes OpAMP socket.
	if err := uc.Execute(ctx, port.RevokeAgentCommand{
		AgentID: validAgent, EnrollmentID: validEnrollment, NodeID: "node-1", Reason: "MANUAL_UNLINK",
	}); err != nil {
		t.Fatalf("happy path error = %v", err)
	}
	if storeCalls != 1 || invalidatorCalls != 1 {
		t.Fatalf("happy path calls store=%d router=%d, want 1/1", storeCalls, invalidatorCalls)
	}

	// Pending-only node (empty agent_id and enrollment_id): delegates to Store, skips Router.
	if err := uc.Execute(ctx, port.RevokeAgentCommand{NodeID: "node-pending-only", Reason: "ASSET_RETIRED"}); err != nil {
		t.Fatalf("pending-only revoke error = %v", err)
	}
	if storeCalls != 2 || invalidatorCalls != 1 {
		t.Fatalf("pending-only calls store=%d router=%d, want 2/1", storeCalls, invalidatorCalls)
	}
}

func TestRevokeAgentDoesNotInvalidateWhenStoreFails(t *testing.T) {
	called := false
	uc := RevokeAgentUseCase{
		Store: revokeStoreFunc(func(context.Context, port.RevokeAgentCommand) error {
			return domain.ErrEnrollmentNotFound
		}),
		Router: sessionInvalidatorFunc(func(context.Context, domain.AgentID, string) error {
			called = true
			return nil
		}),
	}
	err := uc.Execute(context.Background(), port.RevokeAgentCommand{
		AgentID:      "bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5",
		EnrollmentID: "85af335b-c08d-434e-b585-d979bccd0715",
	})
	if !errors.Is(err, domain.ErrEnrollmentNotFound) {
		t.Fatalf("got %v, want ErrEnrollmentNotFound", err)
	}
	if called {
		t.Fatal("must not invalidate sessions when DB revoke fails")
	}
}
