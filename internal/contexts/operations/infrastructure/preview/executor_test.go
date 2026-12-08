package preview

import (
	"errors"
	"strings"
	"testing"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/domain"
	"github.com/AR-IMMS/fleet-manager/internal/shared/brancherr"
)

func TestInspectDraftProcessorYAMLGuards(t *testing.T) {
	// 1. Valid stateless attributes redaction draft succeeds cleanly.
	draft, err := inspectDraftProcessorYAML(`
processors:
  attributes/redact:
    actions:
      - key: auth.token
        value: "[REDACTED]"
        action: update
`)
	if err != nil {
		t.Fatalf("expected valid redaction draft, got %v", err)
	}
	if len(draft.processorIDs) != 1 || draft.processorIDs[0] != "attributes/redact" {
		t.Fatalf("unexpected processor IDs: %+v", draft.processorIDs)
	}

	// 2. Rejects exporters / receivers / service blocks -> BRANCH[G05-P02-FullPipelineSandboxReplay].
	var be *brancherr.BranchError
	_, err = inspectDraftProcessorYAML(`
processors:
  batch: {}
exporters:
  otlp_http:
    endpoint: https://evil.example
`)
	if !errors.As(err, &be) || be.Tag != "BRANCH[G05-P02-FullPipelineSandboxReplay]" {
		t.Fatalf("expected FullPipelineSandboxReplay branch error, got %v", err)
	}

	// 3. Rejects stateful processors -> BRANCH[G05-P02-StatefulMultiBatchPreview].
	_, err = inspectDraftProcessorYAML(`
processors:
  tail_sampling: {}
`)
	if !errors.As(err, &be) || be.Tag != "BRANCH[G05-P02-StatefulMultiBatchPreview]" {
		t.Fatalf("expected StatefulMultiBatchPreview branch error, got %v", err)
	}

	// 4. Rejects plaintext secrets inside processor config.
	_, err = inspectDraftProcessorYAML(`
processors:
  transform:
    headers:
      Authorization: Bearer leaked-raw-token
`)
	if !errors.Is(err, domain.ErrInvalidDraftYAML) || strings.Contains(err.Error(), "leaked-raw-token") {
		t.Fatalf("expected redacted ErrInvalidDraftYAML for secret literal, got %v", err)
	}
}
