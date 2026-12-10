package restate

import (
	"context"
	"fmt"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	sdk "github.com/restatedev/sdk-go"
)

// IdentityLifecycleHandler adapts the three existing use cases. No business
// state is stored in Restate and no gate is automatically opened on failure.
type IdentityLifecycleHandler struct {
	gate   usecase.ManageEnrollmentGateUseCase
	unlink usecase.UnlinkInstallationUseCase
}

// NewIdentityLifecycleHandler requires the same stores as HTTP composition.
func NewIdentityLifecycleHandler(gate usecase.ManageEnrollmentGateUseCase, unlink usecase.UnlinkInstallationUseCase) (*IdentityLifecycleHandler, error) {
	if gate.Store == nil || unlink.Store == nil || gate.Lifetimes.DefaultInviteTTL <= 0 || gate.Lifetimes.MaximumInviteTTL < gate.Lifetimes.DefaultInviteTTL || gate.Lifetimes.RecoveryTTL <= 0 {
		return nil, fmt.Errorf("invalid lifecycle handler dependencies")
	}
	return &IdentityLifecycleHandler{gate: gate, unlink: unlink}, nil
}

// Definition explicitly registers a private native service. Only other Restate
// handlers may invoke it; public HTTP ingress is not an authorization boundary.
func (h *IdentityLifecycleHandler) Definition() sdk.ServiceDefinition {
	return sdk.NewService("FleetIdentityLifecycle", sdk.WithIngressPrivate(true)).
		Handler("CloseEnrollmentGate", sdk.NewServiceHandler(h.CloseEnrollmentGate)).
		Handler("UnlinkInstallation", sdk.NewServiceHandler(h.UnlinkInstallation)).
		Handler("CompleteEnrollmentGate", sdk.NewServiceHandler(h.CompleteEnrollmentGate))
}

// CloseEnrollmentGate journals the original acquisition snapshot. A lost
// acknowledgement can repeat the database call using the same operation ID.
func (h *IdentityLifecycleHandler) CloseEnrollmentGate(ctx sdk.Context, r CloseGateRequest) (CloseGateResponse, error) {
	if !validCloseGate(r.SchemaVersion, r.NodeID, r.OperationID) {
		return CloseGateResponse{}, invalidRequest()
	}
	return sdk.Run(ctx, func(runCtx sdk.RunContext) (CloseGateResponse, error) { return h.close(runCtx, r) })
}

// UnlinkInstallation journals technical unlink only; Core owns finalization.
func (h *IdentityLifecycleHandler) UnlinkInstallation(ctx sdk.Context, r UnlinkRequest) (Completion, error) {
	if !validUnlink(r) {
		return Completion{}, invalidRequest()
	}
	return sdk.Run(ctx, func(runCtx sdk.RunContext) (Completion, error) { return h.executeUnlink(runCtx, r) })
}

// CompleteEnrollmentGate releases the exact fence at the caller's request.
func (h *IdentityLifecycleHandler) CompleteEnrollmentGate(ctx sdk.Context, r CompleteGateRequest) (Completion, error) {
	if !validCloseGate(r.SchemaVersion, r.NodeID, r.OperationID) || !validGateVersion(r.Version) || (r.State != "OPEN" && r.State != "CLOSED") {
		return Completion{}, invalidRequest()
	}
	return sdk.Run(ctx, func(runCtx sdk.RunContext) (Completion, error) { return h.complete(runCtx, r) })
}

// close maps the committed snapshot without exposing credentials.
func (h *IdentityLifecycleHandler) close(ctx context.Context, r CloseGateRequest) (CloseGateResponse, error) {
	t, err := h.gate.Close(ctx, r.NodeID, r.OperationID)
	if err != nil {
		return CloseGateResponse{}, mapError(err)
	}
	if (t.ActiveInstallationID == "") != (t.ActiveBindingID == "") {
		return CloseGateResponse{}, mapError(domain.ErrEnrollmentConflict)
	}
	out := CloseGateResponse{NodeID: t.NodeID, OperationID: t.OperationID, Version: t.Version, PreviousState: string(t.PreviousState)}
	if t.ActiveBindingID != "" {
		if _, err := domain.ParseAgentID(t.ActiveInstallationID); err != nil || !domain.IsValidUUIDv4(t.ActiveBindingID) {
			return CloseGateResponse{}, mapError(domain.ErrEnrollmentConflict)
		}
		out.ActiveBinding = &ActiveBinding{InstallationID: t.ActiveInstallationID, BindingID: t.ActiveBindingID}
	}
	return out, nil
}

// executeUnlink delegates the original immutable command on every retry.
func (h *IdentityLifecycleHandler) executeUnlink(ctx context.Context, r UnlinkRequest) (Completion, error) {
	err := h.unlink.Execute(ctx, port.UnlinkInstallationCommand{NodeID: r.NodeID, OperationID: r.OperationID, AgentID: r.AgentID, ExpectedBindingID: r.ExpectedBindingID, GateVersion: r.GateVersion})
	return Completion{Completed: err == nil}, mapError(err)
}

// complete maps the caller's chosen final gate state; it never infers eligibility.
func (h *IdentityLifecycleHandler) complete(ctx context.Context, r CompleteGateRequest) (Completion, error) {
	err := h.gate.Complete(ctx, r.NodeID, r.OperationID, r.Version, domain.EnrollmentGateStatus(r.State))
	return Completion{Completed: err == nil}, mapError(err)
}
