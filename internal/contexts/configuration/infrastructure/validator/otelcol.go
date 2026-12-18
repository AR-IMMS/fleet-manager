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
	"gopkg.in/yaml.v3"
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
// If validation fails solely due to an OS-specific receiver stub (e.g. windowseventlog
// on Linux or journald on Windows), it substitutes that receiver with nop and re-runs
// native validation so the remaining pipelines and components are still verified.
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

	res, err := v.runValidate(ctx, normalizedYAML, envVarNames)
	if err != nil || res.Valid {
		return res, err
	}
	if foreignType := detectSingleForeignOSReceiverError(res.Diagnostics); foreignType != "" {
		if subYAML, ok := substituteForeignOSReceiver(normalizedYAML, foreignType); ok {
			subRes, subErr := v.runValidate(ctx, subYAML, envVarNames)
			if subErr != nil {
				return port.ValidationResult{}, subErr
			}
			if subRes.Valid {
				return port.ValidationResult{
					Valid: true,
					Diagnostics: []string{
						fmt.Sprintf("cross-OS receiver %q skipped on %s; full runtime validation executes on target OS", foreignType, runtime.GOOS),
					},
				}, nil
			}
			return subRes, nil
		}
	}
	return res, nil
}

func (v *OtelcolValidator) runValidate(ctx context.Context, normalizedYAML string, envVarNames []string) (port.ValidationResult, error) {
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

func detectSingleForeignOSReceiverError(diagnostics []string) string {
	joined := strings.Join(diagnostics, "\n")
	switch {
	case runtime.GOOS != "windows" && strings.Contains(joined, "windows eventlog receiver is only supported on Windows"):
		return "windows_event_log"
	case runtime.GOOS != "linux" && strings.Contains(joined, "journald is only supported on linux"):
		return "journald"
	default:
		return ""
	}
}

func substituteForeignOSReceiver(normalizedYAML, foreignType string) (string, bool) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(normalizedYAML), &doc); err != nil || len(doc.Content) == 0 {
		return "", false
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return "", false
	}
	receivers := findYAMLMapping(root, "receivers")
	if receivers == nil || receivers.Kind != yaml.MappingNode {
		return "", false
	}
	replacements := make(map[string]string)
	for i := 0; i+1 < len(receivers.Content); i += 2 {
		id := strings.TrimSpace(receivers.Content[i].Value)
		typ, _, _ := strings.Cut(id, "/")
		typ = strings.TrimSpace(typ)
		if typ != foreignType && (foreignType != "windows_event_log" || typ != "windowseventlog") {
			continue
		}
		replacementID := "nop/cross_os_" + strings.ReplaceAll(id, "/", "_")
		receivers.Content[i].Value = replacementID
		receivers.Content[i+1] = &yaml.Node{Kind: yaml.MappingNode}
		replacements[id] = replacementID
	}
	if len(replacements) == 0 {
		return "", false
	}
	if service := findYAMLMapping(root, "service"); service != nil && service.Kind == yaml.MappingNode {
		if pipelines := findYAMLMapping(service, "pipelines"); pipelines != nil && pipelines.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(pipelines.Content); i += 2 {
				pNode := pipelines.Content[i+1]
				if pNode.Kind != yaml.MappingNode {
					continue
				}
				if pReceivers := findYAMLMapping(pNode, "receivers"); pReceivers != nil && pReceivers.Kind == yaml.SequenceNode {
					for _, item := range pReceivers.Content {
						id := strings.TrimSpace(item.Value)
						if rep, ok := replacements[id]; ok {
							item.Value = rep
						}
					}
				}
			}
		}
	}
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return "", false
	}
	_ = enc.Close()
	return out.String(), true
}

func findYAMLMapping(mapping *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if strings.TrimSpace(mapping.Content[i].Value) == key {
			return mapping.Content[i+1]
		}
	}
	return nil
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
	case upper == "OTLP_ENDPOINT",
		strings.HasSuffix(upper, "_HTTP_ENDPOINT"),
		strings.HasSuffix(upper, "_HTTPS_ENDPOINT"),
		strings.HasSuffix(upper, "_URL"),
		strings.HasSuffix(upper, "_URI"):
		return "https://placeholder.invalid:4317"
	case strings.HasSuffix(upper, "_PORT"):
		return "4317"
	case strings.HasSuffix(upper, "_DIR"):
		return os.TempDir()
	case strings.HasSuffix(upper, "_ENDPOINT"),
		strings.HasSuffix(upper, "_ADDR"):
		return "placeholder.invalid:4317"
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
