package usecase

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/domain"
)

// PreviewProcessorRequest supplies captured snapshot items and draft processor YAML for isolated execution.
type PreviewProcessorRequest struct {
	Signal             string
	SnapshotItemsJSON  []string
	DraftProcessorYAML string
	MultiBatch         bool
	ActorID            string
}

// PreviewProcessorResult returns unchanged before items, transformed after items, and redacted warnings.
type PreviewProcessorResult struct {
	BeforeJSON []string
	AfterJSON  []string
	Warnings   []string
}

// PreviewProcessorUseCase validates bounds and delegates isolated preview execution.
type PreviewProcessorUseCase struct {
	Executor port.PreviewExecutor
}

// Execute validates inputs and runs the zero-network ephemeral Collector preview.
func (uc PreviewProcessorUseCase) Execute(ctx context.Context, req PreviewProcessorRequest) (PreviewProcessorResult, error) {
	if ctx == nil {
		return PreviewProcessorResult{}, fmt.Errorf("%w: context is required", domain.ErrInvalidRequest)
	}
	if req.MultiBatch {
		return PreviewProcessorResult{}, domain.ErrStatefulMultiBatchPreview("multi_batch preview mode requested")
	}
	if uc.Executor == nil {
		return PreviewProcessorResult{}, fmt.Errorf("%w: preview executor is unavailable", domain.ErrPreviewUnavailable)
	}
	if err := domain.ValidateActorID(req.ActorID); err != nil {
		return PreviewProcessorResult{}, err
	}
	signal := strings.TrimSpace(req.Signal)
	if !domain.ValidateSignal(signal) {
		return PreviewProcessorResult{}, fmt.Errorf("%w: signal must be traces, metrics, or logs", domain.ErrInvalidRequest)
	}
	if len(req.SnapshotItemsJSON) == 0 || len(req.SnapshotItemsJSON) > domain.MaxSnapshotItems {
		return PreviewProcessorResult{}, fmt.Errorf("%w: snapshot_items_json must contain 1..%d items", domain.ErrInvalidRequest, domain.MaxSnapshotItems)
	}

	before := make([]string, 0, len(req.SnapshotItemsJSON))
	totalBytes := 0
	for i, item := range req.SnapshotItemsJSON {
		trimmed := strings.TrimSpace(item)
		if !json.Valid([]byte(trimmed)) {
			return PreviewProcessorResult{}, fmt.Errorf("%w: snapshot_items_json[%d] must be valid JSON", domain.ErrInvalidRequest, i)
		}
		totalBytes += len(trimmed)
		if totalBytes > domain.MaxSnapshotBytes {
			return PreviewProcessorResult{}, fmt.Errorf("%w: snapshot_items_json total exceeds %d bytes", domain.ErrInvalidRequest, domain.MaxSnapshotBytes)
		}
		before = append(before, trimmed)
	}

	normalizedDraft := domain.NormalizeYAML(req.DraftProcessorYAML)
	if err := domain.ValidateDraftYAMLInput(normalizedDraft); err != nil {
		return PreviewProcessorResult{}, err
	}

	after, warnings, err := uc.Executor.Execute(ctx, signal, slices.Clone(before), normalizedDraft)
	if err != nil {
		return PreviewProcessorResult{}, err
	}
	redactedWarnings := make([]string, len(warnings))
	for i, w := range warnings {
		redactedWarnings[i] = domain.RedactText(w)
	}
	return PreviewProcessorResult{
		BeforeJSON: before,
		AfterJSON:  after,
		Warnings:   redactedWarnings,
	}, nil
}
