package restate

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	sdk "github.com/restatedev/sdk-go"
)

// lifecycleStore records application commands without simulating durability.
type lifecycleStore struct {
	transition port.EnrollmentGateTransition
	unlink     port.UnlinkInstallationCommand
	completion CompleteGateRequest
	err        error
}

func (s *lifecycleStore) CloseGate(_ context.Context, node, operation string) (port.EnrollmentGateTransition, error) {
	s.transition.NodeID = node
	s.transition.OperationID = operation
	return s.transition, s.err
}
func (s *lifecycleStore) CompleteGate(_ context.Context, node, operation string, version int64, state domain.EnrollmentGateStatus) error {
	s.completion = CompleteGateRequest{NodeID: node, OperationID: operation, Version: version, State: string(state)}
	return s.err
}
func (s *lifecycleStore) UnlinkInstallation(_ context.Context, cmd port.UnlinkInstallationCommand) error {
	s.unlink = cmd
	return s.err
}

func TestLifecycleDefinitionAndMapping(t *testing.T) {
	const (
		agentUUID    = "11111111-1111-4111-8111-111111111111"
		enrollmentID = "22222222-2222-4222-8222-222222222222"
	)
	store := &lifecycleStore{transition: port.EnrollmentGateTransition{Version: 5, PreviousState: domain.EnrollmentGateOpen, ActiveInstallationID: agentUUID, ActiveBindingID: enrollmentID}}
	gate := usecase.ManageEnrollmentGateUseCase{Store: store, Lifetimes: usecase.EnrollmentLifetimes{DefaultInviteTTL: time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: time.Hour}}
	h, err := NewIdentityLifecycleHandler(gate, usecase.UnlinkInstallationUseCase{Store: store})
	if err != nil {
		t.Fatal(err)
	}
	d := h.Definition()
	if d.Name() != "FleetIdentityLifecycle" || len(d.Handlers()) != 3 {
		t.Fatal("unexpected definition")
	}
	for _, name := range []string{"CloseEnrollmentGate", "UnlinkInstallation", "CompleteEnrollmentGate"} {
		if _, ok := d.Handlers()[name]; !ok {
			t.Fatal(name)
		}
	}
	ctx := context.Background()
	r, err := h.close(ctx, CloseGateRequest{SchemaVersion: 2, NodeID: "node", OperationID: "operation"})
	if err != nil || r.ActiveBinding == nil || r.ActiveBinding.BindingID != enrollmentID || r.Version != 5 {
		t.Fatalf("bad snapshot: %+v %v", r, err)
	}
	raw, err := json.Marshal(r)
	want := `{"node_id":"node","operation_id":"operation","version":5,"previous_state":"OPEN","active_binding":{"installation_id":"` + agentUUID + `","binding_id":"` + enrollmentID + `"}}`
	if err != nil || string(raw) != want {
		t.Fatalf("unexpected JSON: %s", raw)
	}
	out, err := h.executeUnlink(ctx, UnlinkRequest{SchemaVersion: 2, NodeID: "node", OperationID: "operation", AgentID: agentUUID, ExpectedBindingID: enrollmentID, GateVersion: 5})
	if err != nil || !out.Completed || store.unlink.ExpectedBindingID != enrollmentID || store.unlink.GateVersion != 5 || store.unlink.OperationID != "operation" {
		t.Fatal("unlink mapping failed")
	}
	out, err = h.complete(ctx, CompleteGateRequest{SchemaVersion: 2, NodeID: "node", OperationID: "operation", Version: 5, State: "OPEN"})
	if err != nil || !out.Completed || store.completion.State != "OPEN" || store.completion.Version != 5 {
		t.Fatal("completion mapping failed")
	}
	store.transition.ActiveBindingID = ""
	if _, err := h.close(ctx, CloseGateRequest{NodeID: "node", OperationID: "operation"}); !sdk.IsTerminalError(err) {
		t.Fatal("partial binding accepted")
	}
	store.transition.ActiveBindingID = "not-a-uuidv4"
	if _, err := h.close(ctx, CloseGateRequest{SchemaVersion: 2, NodeID: "node", OperationID: "operation"}); !sdk.IsTerminalError(err) {
		t.Fatal("non-UUIDv4 binding accepted")
	}
}

func TestLifecycleValidationAndErrorClassification(t *testing.T) {
	const (
		agentUUID    = "11111111-1111-4111-8111-111111111111"
		enrollmentID = "22222222-2222-4222-8222-222222222222"
	)
	h := &IdentityLifecycleHandler{}
	if _, err := h.CloseEnrollmentGate(nil, CloseGateRequest{}); !sdk.IsTerminalError(err) {
		t.Fatal("bad close accepted")
	}
	if _, err := h.CloseEnrollmentGate(nil, CloseGateRequest{SchemaVersion: 1, NodeID: "node", OperationID: "op"}); !sdk.IsTerminalError(err) {
		t.Fatal("v1 close accepted")
	}
	if _, err := h.UnlinkInstallation(nil, UnlinkRequest{SchemaVersion: 2, NodeID: "node", OperationID: "op", AgentID: agentUUID, ExpectedBindingID: enrollmentID}); !sdk.IsTerminalError(err) {
		t.Fatal("bad fence accepted")
	}
	if _, err := h.UnlinkInstallation(nil, UnlinkRequest{SchemaVersion: 1, NodeID: "node", OperationID: "op", AgentID: agentUUID, ExpectedBindingID: enrollmentID, GateVersion: 1}); !sdk.IsTerminalError(err) {
		t.Fatal("v1 unlink accepted")
	}
	if _, err := h.UnlinkInstallation(nil, UnlinkRequest{SchemaVersion: 2, NodeID: "node", OperationID: "op", AgentID: agentUUID, ExpectedBindingID: "credential-id", GateVersion: 1}); !sdk.IsTerminalError(err) {
		t.Fatal("non-UUIDv4 binding accepted")
	}
	if _, err := h.CompleteEnrollmentGate(nil, CompleteGateRequest{SchemaVersion: 2, NodeID: "node", OperationID: "op", Version: 1, State: "bad"}); !sdk.IsTerminalError(err) {
		t.Fatal("bad state accepted")
	}
	if _, err := h.CompleteEnrollmentGate(nil, CompleteGateRequest{SchemaVersion: 1, NodeID: "node", OperationID: "op", Version: 1, State: "OPEN"}); !sdk.IsTerminalError(err) {
		t.Fatal("v1 complete accepted")
	}
	if _, err := h.CompleteEnrollmentGate(nil, CompleteGateRequest{SchemaVersion: 2, NodeID: "node", OperationID: "op", Version: maxSafeJSInteger + 1, State: "OPEN"}); !sdk.IsTerminalError(err) {
		t.Fatal("unsafe gate version accepted")
	}
	for _, err := range []error{domain.ErrEnrollmentConflict, domain.ErrEnrollmentNotFound} {
		if !sdk.IsTerminalError(mapError(err)) {
			t.Fatal("business error retried")
		}
	}
	for _, err := range []error{domain.ErrEnrollmentUnavailable, context.DeadlineExceeded, errors.New("secret driver diagnostics")} {
		mapped := mapError(err)
		if mapped == nil || sdk.IsTerminalError(mapped) || mapped.Error() != "lifecycle execution unavailable" {
			t.Fatal("unsafe error mapping")
		}
	}
}
