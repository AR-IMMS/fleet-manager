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
