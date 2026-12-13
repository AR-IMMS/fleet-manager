package restate

import (
	"context"
	"strings"
	"testing"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
	sdk "github.com/restatedev/sdk-go"
)

type stubRevisions struct{}

func (stubRevisions) GetValidatedRevision(context.Context, string) (port.RevisionSnapshot, error) {
	return port.RevisionSnapshot{}, domain.ErrRevisionNotFound
}

type stubDelivery struct{}

func (stubDelivery) CheckLiveCompatibility(context.Context, string, []port.RevisionComponent) (port.CompatibilityCheck, error) {
	return port.CompatibilityCheck{}, nil
}

func (stubDelivery) PushRemoteConfig(context.Context, string, string, []byte, []byte) error {
	return nil
}

type stubStore struct{}

func (stubStore) GetByAgentID(context.Context, string) (domain.Assignment, error) {
	return domain.Assignment{}, domain.ErrAssignmentNotFound
}

func (stubStore) Upsert(context.Context, domain.Assignment) error {
	return nil
}

func (stubStore) ListPolicyManaged(context.Context) ([]domain.Assignment, error) {
	return nil, nil
}

func (stubStore) ListPending(context.Context) ([]domain.Assignment, error) {
	return nil, nil
}

func (stubStore) FindByAgentIDs(context.Context, []string) (map[string]domain.Assignment, error) {
	return map[string]domain.Assignment{}, nil
}

func TestAgentReconcilerObjectDefinitionAndErrors(t *testing.T) {
	if _, err := NewAgentReconcilerObject(usecase.AgentReconcilerUseCase{}); err == nil {
		t.Fatal("expected error for incomplete dependencies")
	}

	obj, err := NewAgentReconcilerObject(usecase.AgentReconcilerUseCase{
		Revisions: stubRevisions{},
		Delivery:  stubDelivery{},
		Store:     stubStore{},
	})
	if err != nil {
		t.Fatalf("NewAgentReconcilerObject failed: %v", err)
	}
	def := obj.Definition()
	if def.Name() != ObjectName || len(def.Handlers()) != 6 {
		t.Fatalf("unexpected Restate Object definition: name=%q handlers=%d", def.Name(), len(def.Handlers()))
	}

	termErr := mapError(domain.ErrNonLinuxRemoteConfig("windows"))
	if termErr == nil || !strings.Contains(termErr.Error(), "[ROLLOUT:NON_LINUX]") {
		t.Fatalf("expected [ROLLOUT:NON_LINUX] terminal marker, got %v", termErr)
	}
	var te sdk.TerminalError
	_ = te
	if retryErr := mapError(domain.ErrStoreUnavailable); retryErr == nil || strings.Contains(retryErr.Error(), "[ROLLOUT:") {
		t.Fatalf("expected non-terminal retryable error for store unavailability, got %v", retryErr)
	}
}
