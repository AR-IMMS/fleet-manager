package domain

import (
	"errors"
	"testing"

	"github.com/AR-IMMS/fleet-manager/internal/shared/brancherr"
)

func TestOperationsBranchErrorsAndValidation(t *testing.T) {
	cases := []struct {
		err      error
		kind     brancherr.Kind
		reason   string
		tag      string
		fallback string
		wrapped  error
	}{
		{
			err:    ErrContinuousLiveTapStreaming(),
			kind:   brancherr.KindDeferred,
			reason: "CONTINUOUS_LIVE_TAP_DEFERRED",
			tag:    "BRANCH[G05-P01-ContinuousLiveTapStreaming]",
		},
		{
			err:    ErrPersistentSampleReplay(),
			kind:   brancherr.KindDeferred,
			reason: "PERSISTENT_SAMPLE_REPLAY_DEFERRED",
			tag:    "BRANCH[G05-P01-PersistentSampleReplay]",
		},
		{
			err:      ErrStatefulMultiBatchPreview("tail_sampling"),
			kind:     brancherr.KindSafeFallback,
			reason:   "STATEFUL_PREVIEW_UNSUPPORTED",
			tag:      "BRANCH[G05-P02-StatefulMultiBatchPreview]",
			fallback: "USE_STATELESS_PROCESSOR_ONLY",
			wrapped:  ErrInvalidDraftYAML,
		},
		{
			err:      ErrFullPipelineSandboxReplay("exporters block"),
			kind:     brancherr.KindSafeFallback,
			reason:   "FULL_PIPELINE_PREVIEW_FORBIDDEN",
			tag:      "BRANCH[G05-P02-FullPipelineSandboxReplay]",
			fallback: "SUPPLY_PROCESSORS_ONLY",
			wrapped:  ErrInvalidDraftYAML,
		},
	}

	for _, tc := range cases {
		var be *brancherr.BranchError
		if !errors.As(tc.err, &be) || be.Kind != tc.kind || be.Reason != tc.reason || be.Tag != tc.tag || be.Fallback != tc.fallback {
			t.Fatalf("unexpected branch error %+v", be)
		}
		if tc.wrapped != nil && !errors.Is(tc.err, tc.wrapped) {
			t.Fatalf("expected error to wrap %v", tc.wrapped)
		}
	}

	id, err := NewSnapshotID()
	if err != nil || !IsValidUUID(id) {
		t.Fatalf("expected valid UUID snapshot ID, got %q err=%v", id, err)
	}
	if !ValidateSignal("traces") || !ValidateSignal("metrics") || !ValidateSignal("logs") || ValidateSignal("events") {
		t.Fatal("ValidateSignal failed")
	}
}
