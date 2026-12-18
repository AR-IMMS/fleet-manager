package validator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/infrastructure/yamlparse"
)

// TestHelperProcess emulates an otelcol binary via ExtraArgs so production env
// isolation remains completely intact during unit tests.
func TestHelperProcess(t *testing.T) {
	idx := slices.Index(os.Args, "--")
	if idx < 0 || idx+1 >= len(os.Args) {
		return
	}
	mode := ""
	configPath := ""
	for _, arg := range os.Args[idx+1:] {
		switch {
		case strings.HasPrefix(arg, "mode="):
			mode = strings.TrimPrefix(arg, "mode=")
		case strings.HasPrefix(arg, "--config=file:"):
			configPath = strings.TrimPrefix(arg, "--config=file:")
		}
	}
	if mode == "" {
		return
	}
	switch mode {
	case "sleep":
		time.Sleep(2 * time.Second)
	case "fail":
		fmt.Fprintf(os.Stderr, "%s\nError: invalid configuration at %s: unknown receiver \"bad\"\n", unsetEnvWarningFragment, configPath)
		os.Exit(1)
	case "check_isolation":
		if _, leaked := os.LookupEnv("FLEET_TEST_HOST_SECRET"); leaked {
			fmt.Fprintln(os.Stderr, "host secret leaked into child env")
			os.Exit(3)
		}
		if os.Getenv("OTLP_ENDPOINT") != "https://placeholder.invalid:4317" || os.Getenv("OTLP_TOKEN") != "arimms-validation-placeholder" {
			fmt.Fprintf(os.Stderr, "missing expected synthetic placeholders\n")
			os.Exit(4)
		}
		if _, err := os.Stat(configPath); err != nil {
			fmt.Fprintf(os.Stderr, "config temp file unreadable: %v\n", err)
			os.Exit(5)
		}
		os.Exit(0)
	}
	os.Exit(0)
}

func TestOtelcolValidatorUnconfiguredFailsClosed(t *testing.T) {
	v := NewOtelcolValidator(Options{})
	_, err := v.Validate(context.Background(), "receivers:\n  otlp:\n", nil)
	if !errors.Is(err, domain.ErrValidatorUnavailable) {
		t.Fatalf("expected ErrValidatorUnavailable, got %v", err)
	}
}

func TestOtelcolValidatorEnvIsolationTempCleanupAndDiagnostics(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	t.Setenv("FLEET_TEST_HOST_SECRET", "super-secret-host-value")

	beforeMatches, _ := filepath.Glob(filepath.Join(os.TempDir(), "fleet-otelcol-validate-*.yaml"))

	vOK := NewOtelcolValidator(Options{
		BinaryPath: exe,
		Timeout:    3 * time.Second,
		ExtraArgs:  []string{"-test.run=^TestHelperProcess$", "--", "mode=check_isolation"},
	})
	res, err := vOK.Validate(context.Background(), "receivers:\n  otlp:\n", []string{"OTLP_ENDPOINT", "OTLP_TOKEN"})
	if err != nil {
		t.Fatalf("check_isolation Validate() failed: %v", err)
	}
	if !res.Valid {
		t.Fatalf("expected Valid=true, diagnostics=%v", res.Diagnostics)
	}

	vFail := NewOtelcolValidator(Options{
		BinaryPath: exe,
		Timeout:    3 * time.Second,
		ExtraArgs:  []string{"-test.run=^TestHelperProcess$", "--", "mode=fail"},
	})
	failRes, err := vFail.Validate(context.Background(), "receivers:\n  bad:\n", nil)
	if err != nil {
		t.Fatalf("fail Validate() returned unexpected infra error: %v", err)
	}
	if failRes.Valid || len(failRes.Diagnostics) != 1 {
		t.Fatalf("expected 1 sanitized diagnostic line, got %+v", failRes)
	}
	if !strings.Contains(failRes.Diagnostics[0], "<config>") || strings.Contains(failRes.Diagnostics[0], os.TempDir()) {
		t.Fatalf("expected temp path redacted to <config>, got %q", failRes.Diagnostics[0])
	}

	vTimeout := NewOtelcolValidator(Options{
		BinaryPath: exe,
		Timeout:    150 * time.Millisecond,
		ExtraArgs:  []string{"-test.run=^TestHelperProcess$", "--", "mode=sleep"},
	})
	if _, err := vTimeout.Validate(context.Background(), "receivers:\n  otlp:\n", nil); !errors.Is(err, domain.ErrValidatorUnavailable) {
		t.Fatalf("expected ErrValidatorUnavailable on timeout, got %v", err)
	}

	afterMatches, _ := filepath.Glob(filepath.Join(os.TempDir(), "fleet-otelcol-validate-*.yaml"))
	if len(afterMatches) > len(beforeMatches) {
		t.Fatalf("temp YAML files leaked in %s: before=%d after=%d", os.TempDir(), len(beforeMatches), len(afterMatches))
	}
}

func TestOtelcolValidatorRealBinary(t *testing.T) {
	bin := strings.TrimSpace(os.Getenv("FLEET_TEST_OTELCOL_BIN"))
	if bin == "" {
		t.Skip("set FLEET_TEST_OTELCOL_BIN to run real OTel Collector validation tests")
	}
	t.Setenv("FLEET_TEST_HOST_SECRET", "top-secret-host-only")

	v := NewOtelcolValidator(Options{BinaryPath: bin, Timeout: 10 * time.Second})
	guard := yamlparse.NewSecretGuard()

	t.Run("valid YAML with env references passes offline", func(t *testing.T) {
		rawYAML := `
receivers:
  otlp:
    protocols:
      grpc:
        endpoint: 127.0.0.1:4317
processors:
  batch: {}
exporters:
  otlphttp:
    endpoint: ${env:OTLP_ENDPOINT}
    headers:
      Authorization: Bearer ${env:OTLP_TOKEN}
service:
  pipelines:
    traces:
      receivers: [otlp]
      processors: [batch]
      exporters: [otlphttp]
`
		envVars, err := guard.Check(rawYAML)
		if err != nil {
			t.Fatalf("SecretGuard failed: %v", err)
		}
		res, err := v.Validate(context.Background(), rawYAML, envVars)
		if err != nil {
			t.Fatalf("real Validate() returned error: %v", err)
		}
		if !res.Valid {
			t.Fatalf("expected real Collector YAML to validate cleanly, diagnostics=%v", res.Diagnostics)
		}
	})

	t.Run("unknown receiver or pipeline fails validation cleanly", func(t *testing.T) {
		rawYAML := `
receivers:
  nonexistent_receiver_xyz: {}
exporters:
  debug: {}
service:
  pipelines:
    traces:
      receivers: [nonexistent_receiver_xyz]
      exporters: [debug]
`
		res, err := v.Validate(context.Background(), rawYAML, nil)
		if err != nil {
			t.Fatalf("real Validate() returned unexpected infra error: %v", err)
		}
		if res.Valid || len(res.Diagnostics) == 0 {
			t.Fatalf("expected invalid config diagnostics, got %+v", res)
		}
	})

	t.Run("referenced host secret env is isolated from validator subprocess", func(t *testing.T) {
		rawYAML := `
receivers:
  otlp:
    protocols:
      grpc:
        endpoint: ${env:FLEET_TEST_HOST_SECRET}
exporters:
  debug: {}
service:
  pipelines:
    traces:
      receivers: [otlp]
      exporters: [debug]
`
		envVars, err := guard.Check(rawYAML)
		if err != nil {
			t.Fatalf("SecretGuard failed: %v", err)
		}
		res, err := v.Validate(context.Background(), rawYAML, envVars)
		if err != nil {
			t.Fatalf("Validate() returned unexpected infra error: %v", err)
		}
		if !res.Valid {
			t.Fatalf("expected synthetic placeholder to replace host secret cleanly, diagnostics=%v", res.Diagnostics)
		}
		joined := strings.Join(res.Diagnostics, "\n")
		if strings.Contains(joined, "top-secret-host-only") {
			t.Fatalf("host secret leaked into diagnostics: %q", joined)
		}
	})
}

func TestSyntheticPlaceholdersAndCrossOSSubstitution(t *testing.T) {
	urlVars := []string{"OTLP_ENDPOINT", "OTLP_HTTP_ENDPOINT", "CUSTOM_HTTPS_ENDPOINT", "TARGET_URL", "DB_URI"}
	for _, name := range urlVars {
		if got := syntheticPlaceholder(name); got != "https://placeholder.invalid:4317" {
			t.Fatalf("%s placeholder = %q, want https://placeholder.invalid:4317", name, got)
		}
	}
	tcpVars := []string{"OTEL_GATEWAY_ENDPOINT", "REDIS_ENDPOINT", "POSTGRES_ENDPOINT", "SERVICE_ADDR"}
	for _, name := range tcpVars {
		if got := syntheticPlaceholder(name); got != "placeholder.invalid:4317" {
			t.Fatalf("%s placeholder = %q, want placeholder.invalid:4317", name, got)
		}
	}
	if got := syntheticPlaceholder("AR_IMMS_COLLECTOR_STORAGE_DIR"); got != os.TempDir() {
		t.Fatalf("AR_IMMS_COLLECTOR_STORAGE_DIR placeholder = %q, want %q", got, os.TempDir())
	}

	rawYAML := `receivers:
  journald:
    directory: /var/log/journal
  file_log:
    include: [/var/log/app.log]
exporters:
  nop: {}
service:
  pipelines:
    logs:
      receivers: [journald, file_log]
      exporters: [nop]
`
	sub, ok := substituteForeignOSReceiver(rawYAML, "journald")
	if !ok {
		t.Fatal("expected substituteForeignOSReceiver to match journald")
	}
	if strings.Contains(sub, "\n  journald:") || !strings.Contains(sub, "nop/cross_os_journald:") || !strings.Contains(sub, "file_log") {
		t.Fatalf("unexpected substituted YAML:\n%s", sub)
	}
}
