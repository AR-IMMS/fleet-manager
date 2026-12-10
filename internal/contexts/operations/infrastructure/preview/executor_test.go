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

func TestInspectDraftProcessorYAMLRejectsAliasBomb(t *testing.T) {
	var b strings.Builder
	b.WriteString("processors:\n  attributes/bomb:\n    a0: &a0 [\"x\", \"y\"]\n")
	for i := 1; i <= 25; i++ {
		b.WriteString("    a")
		b.WriteString(itoa(i))
		b.WriteString(": &a")
		b.WriteString(itoa(i))
		b.WriteString(" [*a")
		b.WriteString(itoa(i - 1))
		b.WriteString(", *a")
		b.WriteString(itoa(i - 1))
		b.WriteString("]\n")
	}
	_, err := inspectDraftProcessorYAML(b.String())
	if !errors.Is(err, domain.ErrInvalidDraftYAML) {
		t.Fatalf("expected ErrInvalidDraftYAML for 25-level YAML alias bomb, got %v", err)
	}
}

func TestRedactWarningsRedactsSecretsAndSandboxPath(t *testing.T) {
	const (
		bearerCanary   = "sk_live_preview_bearer_9988"
		apiKeyCanary   = "preview_apikey_secret_1234"
		passwordCanary = "preview_password_xyz789"
	)
	tmpDir := "/tmp/arimms-preview-12345"
	stderr := strings.Join([]string{
		"info: startup completed",
		"warn: failed reading " + tmpDir + "/config.yaml Authorization: Bearer " + bearerCanary,
		"error: upstream rejected api_key=" + apiKeyCanary + " password=" + passwordCanary,
	}, "\n")

	warnings := redactWarnings(tmpDir, stderr, "")
	if len(warnings) != 2 {
		t.Fatalf("expected 2 redacted warnings, got %d: %v", len(warnings), warnings)
	}
	joined := strings.Join(warnings, "\n")
	if strings.Contains(joined, tmpDir) {
		t.Fatalf("sandbox path leaked in warnings: %s", joined)
	}
	if !strings.Contains(joined, "<sandbox>") {
		t.Fatalf("expected <sandbox> replacement in warnings: %s", joined)
	}
	for _, secret := range []string{bearerCanary, apiKeyCanary, passwordCanary} {
		if strings.Contains(joined, secret) {
			t.Fatalf("secret canary %q leaked in warnings: %s", secret, joined)
		}
	}
	if !strings.Contains(joined, "[REDACTED]") {
		t.Fatalf("expected [REDACTED] marker in warnings: %s", joined)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
