package usecase

import (
	"context"
	"errors"
	"testing"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
)

// enrollmentRevokerFunc records the exact application command without a database.
type enrollmentRevokerFunc func(context.Context, port.RevokeEnrollmentCommand) error

func (f enrollmentRevokerFunc) RevokeEnrollment(ctx context.Context, c port.RevokeEnrollmentCommand) error {
	return f(ctx, c)
}

// TestRevokeEnrollmentCredentials validates the boundary and error propagation.
func TestRevokeEnrollmentCredentials(t *testing.T) {
	ctx := context.Background()
	target := port.RevokeEnrollmentCommand{AgentID: "agent", NodeID: "node", ExpectedBindingID: "binding"}
	sentinel := errors.New("store failure")
	calls := 0
	u := RevokeEnrollmentCredentialsUseCase{Revoker: enrollmentRevokerFunc(func(_ context.Context, c port.RevokeEnrollmentCommand) error {
		calls++
		if c != target {
			t.Fatal("changed target")
		}
		return sentinel
	})}
	for _, bad := range []port.RevokeEnrollmentCommand{{}, {AgentID: " agent", NodeID: "node", ExpectedBindingID: "binding"}, {AgentID: "agent", NodeID: "", ExpectedBindingID: "binding"}, {AgentID: "agent", NodeID: "node", ExpectedBindingID: ""}} {
		if err := u.Execute(ctx, bad); err == nil {
			t.Fatal("accepted invalid command")
		}
	}
	if calls != 0 {
		t.Fatal("invalid command reached adapter")
	}
	if err := u.Execute(ctx, target); !errors.Is(err, sentinel) || calls != 1 {
		t.Fatalf("delegation: %v, %d", err, calls)
	}
	if err := (RevokeEnrollmentCredentialsUseCase{}).Execute(ctx, target); err == nil {
		t.Fatal("missing revoker accepted")
	}
}
