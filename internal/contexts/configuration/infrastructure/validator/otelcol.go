// Package validator executes offline OpenTelemetry Collector configuration validation.
package validator

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
)

const (
	defaultTimeout          = 10 * time.Second
	defaultConcurrency      = 4
	maxOutputBytes          = 64 * 1024
	unsetEnvWarningFragment = "Configuration references unset environment variable"
)

// OtelcolValidator invokes `ar-imms-otelcol validate --config=file:<tmp>` in a
// bounded, environment-isolated subprocess.
type OtelcolValidator struct {
	binaryPath string
	timeout    time.Duration
	sem        chan struct{}
	extraArgs  []string
}

// Options configures OtelcolValidator behavior.
type Options struct {
	BinaryPath     string
	Timeout        time.Duration
	MaxConcurrency int
	ExtraArgs      []string
}

// NewOtelcolValidator constructs a bounded native Collector validator.
func NewOtelcolValidator(opts Options) *OtelcolValidator {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	concurrency := opts.MaxConcurrency
	if concurrency <= 0 {
		concurrency = defaultConcurrency
	}
	return &OtelcolValidator{
		binaryPath: strings.TrimSpace(opts.BinaryPath),
		timeout:    timeout,
		sem:        make(chan struct{}, concurrency),
		extraArgs:  append([]string(nil), opts.ExtraArgs...),
	}
}

// Validate writes normalized YAML to a temporary 0600 file and runs native `validate`.
func (v *OtelcolValidator) Validate(ctx context.Context, normalizedYAML string, envVarNames []string) (port.ValidationResult, error) {
	if ctx == nil {
		return port.ValidationResult{}, fmt.Errorf("%w: validation context is required", domain.ErrValidatorUnavailable)
	}
	if v == nil || v.binaryPath == "" {
		return port.ValidationResult{}, fmt.Errorf("%w: FLEET_OTELCOL_VALIDATOR_BIN is not configured", domain.ErrValidatorUnavailable)
	}

	select {
	case v.sem <- struct{}{}:
		defer func() { <-v.sem }()
	case <-ctx.Done():
		return port.ValidationResult{}, fmt.Errorf("%w: %v", domain.ErrValidatorUnavailable, ctx.Err())
	}

	tmpFile, err := os.CreateTemp("", "fleet-otelcol-validate-*.yaml")
	if err != nil {
		return port.ValidationResult{}, fmt.Errorf("%w: create temp config: %v", domain.ErrValidatorUnavailable, err)
	}
	tmpPath := tmpFile.Name()
	defer func() { _ = os.Remove(tmpPath) }()

	if err := tmpFile.Chmod(0o600); err != nil {
		_ = tmpFile.Close()
		return port.ValidationResult{}, fmt.Errorf("%w: chmod temp config: %v", domain.ErrValidatorUnavailable, err)
	}
	if _, err := tmpFile.WriteString(normalizedYAML); err != nil {
		_ = tmpFile.Close()
		return port.ValidationResult{}, fmt.Errorf("%w: write temp config: %v", domain.ErrValidatorUnavailable, err)
	}
	if err := tmpFile.Close(); err != nil {
		return port.ValidationResult{}, fmt.Errorf("%w: close temp config: %v", domain.ErrValidatorUnavailable, err)
	}

	runCtx, cancel := context.WithTimeout(ctx, v.timeout)
	defer cancel()

	args := make([]string, 0, len(v.extraArgs)+2)
	args = append(args, v.extraArgs...)
	args = append(args, "validate", "--config=file:"+tmpPath)

	// #nosec G204 -- BinaryPath comes from validated platform config and args are fixed flags.
	cmd := exec.CommandContext(runCtx, v.binaryPath, args...)
	cmd.Env = buildIsolatedEnv(envVarNames)

	stdout := newLimitedBuffer(maxOutputBytes)
	stderr := newLimitedBuffer(maxOutputBytes)
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	runErr := cmd.Run()
	if runErr == nil {
		return port.ValidationResult{Valid: true}, nil
	}
	if runCtx.Err() != nil {
		return port.ValidationResult{}, fmt.Errorf("%w: validator subprocess timed out or canceled", domain.ErrValidatorUnavailable)
	}
	var exitErr *exec.ExitError
	if errors.As(runErr, &exitErr) {
		diagnostics := formatDiagnostics(tmpPath, stderr.String(), stdout.String())
		if len(diagnostics) == 0 {
			diagnostics = []string{fmt.Sprintf("otelcol validate exited with code %d", exitErr.ExitCode())}
		}
		return port.ValidationResult{Valid: false, Diagnostics: diagnostics}, nil
	}
	return port.ValidationResult{}, fmt.Errorf("%w: failed to execute validator binary: %v", domain.ErrValidatorUnavailable, runErr)
}

func buildIsolatedEnv(envVarNames []string) []string {
	env := make([]string, 0, len(envVarNames)+4)
	if runtime.GOOS == "windows" {
		for _, key := range []string{"SYSTEMROOT", "WINDIR", "TEMP", "TMP"} {
			if val, ok := os.LookupEnv(key); ok && val != "" {
				env = append(env, key+"="+val)
			}
		}
	} else {
		env = append(env, "PATH=/usr/local/bin:/usr/bin:/bin")
	}
	for _, name := range envVarNames {
		if name == "" {
			continue
		}
		env = append(env, name+"="+syntheticPlaceholder(name))
	}
	return env
}

func syntheticPlaceholder(name string) string {
	upper := strings.ToUpper(name)
	switch {
	case strings.HasSuffix(upper, "_PORT"):
		return "4317"
	case strings.HasSuffix(upper, "_ENDPOINT"),
		strings.HasSuffix(upper, "_URL"),
		strings.HasSuffix(upper, "_URI"),
		strings.HasSuffix(upper, "_ADDR"):
		return "https://placeholder.invalid:4317"
	case strings.HasSuffix(upper, "_HOST"):
		return "placeholder.invalid"
	default:
		return "arimms-validation-placeholder"
	}
}

func formatDiagnostics(tmpPath, stderrText, stdoutText string) []string {
	combined := strings.TrimSpace(stderrText)
	if combined == "" {
		combined = strings.TrimSpace(stdoutText)
	} else if st := strings.TrimSpace(stdoutText); st != "" {
		combined = combined + "\n" + st
	}
	if combined == "" {
		return nil
	}
	lines := strings.Split(strings.ReplaceAll(combined, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.Contains(line, unsetEnvWarningFragment) {
			continue
		}
		line = strings.ReplaceAll(line, tmpPath, "<config>")
		out = append(out, line)
		if len(out) >= domain.MaxDiagnosticsCount {
			break
		}
	}
	return out
}

type limitedBuffer struct {
	limit int
	buf   bytes.Buffer
}

func newLimitedBuffer(limit int) *limitedBuffer {
	return &limitedBuffer{limit: limit}
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.buf.Len() >= b.limit {
		return len(p), nil
	}
	remain := b.limit - b.buf.Len()
	if len(p) > remain {
		_, _ = b.buf.Write(p[:remain])
		return len(p), nil
	}
	_, _ = b.buf.Write(p)
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	return b.buf.String()
}
