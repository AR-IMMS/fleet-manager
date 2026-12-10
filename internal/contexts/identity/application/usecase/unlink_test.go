package usecase

import (
	"context"
	"errors"
	"testing"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

type unlinkStoreFunc func(context.Context, port.UnlinkInstallationCommand) error

func (f unlinkStoreFunc) UnlinkInstallation(ctx context.Context, c port.UnlinkInstallationCommand) error {
	return f(ctx, c)
}

// TestUnlinkInstallationUseCase verifies malformed fences never reach persistence.
func TestUnlinkInstallationUseCase(t *testing.T) {
	ctx := context.Background()
	cmd := port.UnlinkInstallationCommand{OperationID: "op", NodeID: "node", AgentID: "agent", ExpectedBindingID: "binding", GateVersion: 1}
	calls := 0
	u := UnlinkInstallationUseCase{Store: unlinkStoreFunc(func(_ context.Context, c port.UnlinkInstallationCommand) error {
		calls++
		if c != cmd {
			t.Fatal("changed target")
		}
		return domain.ErrEnrollmentUnavailable
	})}
	for _, bad := range []port.UnlinkInstallationCommand{{}, {OperationID: " op", NodeID: "node", AgentID: "agent", ExpectedBindingID: "binding", GateVersion: 1}} {
		if !errors.Is(u.Execute(ctx, bad), domain.ErrEnrollmentConflict) {
			t.Fatal("invalid command accepted")
		}
	}
	if calls != 0 {
		t.Fatal("invalid command delegated")
	}
	if !errors.Is(u.Execute(ctx, cmd), domain.ErrEnrollmentUnavailable) || calls != 1 {
		t.Fatal("delegation failed")
	}
	if !errors.Is((UnlinkInstallationUseCase{}).Execute(ctx, cmd), domain.ErrEnrollmentUnavailable) {
		t.Fatal("missing store accepted")
	}
}

type invalidatorFunc func(domain.AgentID, string)

func (f invalidatorFunc) InvalidateEnrollment(id domain.AgentID, enrollment string) {
	f(id, enrollment)
}

func TestUnlinkInvalidatesOnlyAfterSuccessfulCommit(t *testing.T) {
	cmd := port.UnlinkInstallationCommand{OperationID: "op", NodeID: "node", AgentID: "bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5", ExpectedBindingID: "85af335b-c08d-434e-b585-d979bccd0715", GateVersion: 1}
	committed := false
	called := 0
	u := UnlinkInstallationUseCase{Store: unlinkStoreFunc(func(context.Context, port.UnlinkInstallationCommand) error {
		if !committed {
			return domain.ErrEnrollmentUnavailable
		}
		return nil
	}), Sessions: invalidatorFunc(func(id domain.AgentID, enrollment string) {
		if !committed || id.String() != cmd.AgentID || enrollment != cmd.ExpectedBindingID {
			t.Fatal("wrong invalidation fence")
		}
		called++
	})}
	if u.Execute(context.Background(), cmd) == nil || called != 0 {
		t.Fatal("invalidated before commit")
	}
	committed = true
	if u.Execute(context.Background(), cmd) != nil || called != 1 {
		t.Fatal("missing post-commit invalidation")
	}
}
