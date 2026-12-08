package usecase

import (
	"context"
	"errors"
	"testing"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/domain"
	"github.com/AR-IMMS/fleet-manager/internal/shared/brancherr"
)

type stubCustomClient struct {
	resp []byte
	err  error
}

func (s stubCustomClient) SendCustomMessage(context.Context, string, string, string, string, []byte) ([]byte, error) {
	return s.resp, s.err
}

type stubPreviewExec struct {
	after    []string
	warnings []string
	err      error
}

func (s stubPreviewExec) Execute(context.Context, string, []string, string) ([]string, []string, error) {
	return s.after, s.warnings, s.err
}

func TestCaptureSnapshotUseCaseBoundsAndBranches(t *testing.T) {
	agentID := "11111111-1111-4111-8111-111111111111"
	uc := CaptureSnapshotUseCase{
		Client: stubCustomClient{
			resp: []byte(`{"correlation_id":"x","signal":"traces","items":[{"a":1},{"a":2}],"truncated":false}`),
		},
	}

	var be *brancherr.BranchError
	if _, err := uc.Execute(context.Background(), CaptureSnapshotRequest{AgentID: agentID, ContinuousStream: true, ActorID: "a"}); !errors.As(err, &be) || be.Tag != "BRANCH[G05-P01-ContinuousLiveTapStreaming]" {
		t.Fatalf("expected ContinuousLiveTapStreaming branch, got %v", err)
	}
	if _, err := uc.Execute(context.Background(), CaptureSnapshotRequest{AgentID: agentID, PersistSamples: true, ActorID: "a"}); !errors.As(err, &be) || be.Tag != "BRANCH[G05-P01-PersistentSampleReplay]" {
		t.Fatalf("expected PersistentSampleReplay branch, got %v", err)
	}
	if _, err := uc.Execute(context.Background(), CaptureSnapshotRequest{AgentID: agentID, MaxItems: 21, ActorID: "a"}); !errors.Is(err, domain.ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for max_items > 20, got %v", err)
	}

	res, err := uc.Execute(context.Background(), CaptureSnapshotRequest{AgentID: agentID, Pipeline: "traces", ActorID: "ops-1"})
	if err != nil || len(res.ItemsJSON) != 2 || res.Signal != "traces" {
		t.Fatalf("unexpected capture result: %+v err=%v", res, err)
	}
}

func TestPreviewProcessorUseCaseBoundsAndBranches(t *testing.T) {
	uc := PreviewProcessorUseCase{
		Executor: stubPreviewExec{after: []string{`{"redacted":true}`}},
	}
	var be *brancherr.BranchError
	if _, err := uc.Execute(context.Background(), PreviewProcessorRequest{MultiBatch: true, ActorID: "a"}); !errors.As(err, &be) || be.Tag != "BRANCH[G05-P02-StatefulMultiBatchPreview]" {
		t.Fatalf("expected StatefulMultiBatchPreview branch, got %v", err)
	}
	if _, err := uc.Execute(context.Background(), PreviewProcessorRequest{Signal: "traces", SnapshotItemsJSON: []string{"not-json"}, DraftProcessorYAML: "processors:\n  attributes:\n", ActorID: "a"}); !errors.Is(err, domain.ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest on invalid JSON item, got %v", err)
	}

	res, err := uc.Execute(context.Background(), PreviewProcessorRequest{
		Signal:             "traces",
		SnapshotItemsJSON:  []string{`{"email":"alice@example.com"}`},
		DraftProcessorYAML: "processors:\n  attributes:\n",
		ActorID:            "ops-1",
	})
	if err != nil || len(res.BeforeJSON) != 1 || res.BeforeJSON[0] != `{"email":"alice@example.com"}` || res.AfterJSON[0] != `{"redacted":true}` {
		t.Fatalf("unexpected preview result: %+v err=%v", res, err)
	}
}
