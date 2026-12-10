package preview

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/domain"
	"gopkg.in/yaml.v3"
)

const (
	defaultTimeout     = 5 * time.Second
	defaultConcurrency = 4
	maxOutputBytes     = 256 * 1024
	pollInterval       = 15 * time.Millisecond
)

// Options configures OtelcolPreviewExecutor behavior.
type Options struct {
	BinaryPath     string
	Timeout        time.Duration
	MaxConcurrency int
}

// OtelcolPreviewExecutor runs zero-network ephemeral ar-imms-otelcol processor previews
// using arimms_preview_in and arimms_preview_out, stopping the subprocess immediately upon completion.
type OtelcolPreviewExecutor struct {
	binaryPath string
	timeout    time.Duration
	sem        chan struct{}
}

// NewOtelcolPreviewExecutor constructs a bounded isolated preview executor.
func NewOtelcolPreviewExecutor(opts Options) *OtelcolPreviewExecutor {
	timeout := opts.Timeout
	if timeout <= 0 || timeout > domain.MaxPreviewTimeout {
		timeout = defaultTimeout
	}
	conc := opts.MaxConcurrency
	if conc <= 0 {
		conc = defaultConcurrency
	}
	return &OtelcolPreviewExecutor{
		binaryPath: strings.TrimSpace(opts.BinaryPath),
		timeout:    timeout,
		sem:        make(chan struct{}, conc),
	}
}

// Execute validates draftProcessorYAML, runs isolated single-batch execution, terminates the
// Collector immediately after done.marker appears, and returns after_json + redacted warnings.
func (e *OtelcolPreviewExecutor) Execute(
	ctx context.Context,
	signal string,
	snapshotItems []string,
	draftProcessorYAML string,
) ([]string, []string, error) {
	if ctx == nil {
		return nil, nil, fmt.Errorf("%w: preview context is required", domain.ErrPreviewUnavailable)
	}
	if e == nil || e.binaryPath == "" {
		return nil, nil, fmt.Errorf("%w: FLEET_OTELCOL_VALIDATOR_BIN is not configured", domain.ErrPreviewUnavailable)
	}

	draft, err := inspectDraftProcessorYAML(draftProcessorYAML)
	if err != nil {
		return nil, nil, err
	}

	select {
	case e.sem <- struct{}{}:
		defer func() { <-e.sem }()
	case <-ctx.Done():
		return nil, nil, fmt.Errorf("%w: %v", domain.ErrPreviewUnavailable, ctx.Err())
	}

	tmpDir, err := os.MkdirTemp("", "fleet-preview-*")
	if err != nil {
		return nil, nil, fmt.Errorf("%w: create temp dir: %v", domain.ErrPreviewUnavailable, err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	inputPath := filepath.Join(tmpDir, "input.json")
	outputPath := filepath.Join(tmpDir, "output.json")
	donePath := filepath.Join(tmpDir, "done.marker")
	configPath := filepath.Join(tmpDir, "preview.yaml")

	inputRaw, err := encodeRawItemsArray(snapshotItems)
	if err != nil {
		return nil, nil, err
	}
	if err := os.WriteFile(inputPath, inputRaw, 0o600); err != nil {
		return nil, nil, fmt.Errorf("%w: write preview input: %v", domain.ErrPreviewUnavailable, err)
	}

	synthYAML, err := buildSyntheticPreviewYAML(signal, inputPath, outputPath, donePath, draft)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: build preview config: %v", domain.ErrPreviewFailed, err)
	}
	if err := os.WriteFile(configPath, []byte(synthYAML), 0o600); err != nil {
		return nil, nil, fmt.Errorf("%w: write preview config: %v", domain.ErrPreviewUnavailable, err)
	}

	runCtx, cancel := context.WithTimeout(ctx, e.timeout)
	defer cancel()

	// #nosec G204 -- BinaryPath comes from validated platform config and preview.yaml is generated here.
	cmd := exec.Command(e.binaryPath, "--config=file:"+configPath)
	cmd.Env = buildIsolatedPreviewEnv(draft.envVarNames)

	stdout := newSyncLimitedBuffer(maxOutputBytes)
	stderr := newSyncLimitedBuffer(maxOutputBytes)
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	if err := cmd.Start(); err != nil {
		return nil, nil, fmt.Errorf("%w: start preview binary: %v", domain.ErrPreviewUnavailable, err)
	}

	var waitErr error
	waitDone := make(chan struct{})
	go func() {
		waitErr = cmd.Wait()
		close(waitDone)
	}()

	completed := false
	earlyExitErr := error(nil)
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

waitLoop:
	for {
		select {
		case <-waitDone:
			earlyExitErr = waitErr
			if _, statErr := os.Stat(donePath); statErr == nil {
				completed = true
			}
			break waitLoop
		case <-runCtx.Done():
			stopDaemon(cmd, waitDone)
			return nil, redactWarnings(tmpDir, stderr.String(), stdout.String()), fmt.Errorf("%w: preview execution timed out", domain.ErrPreviewFailed)
		case <-ticker.C:
			if _, statErr := os.Stat(donePath); statErr == nil || strings.Contains(stdout.String(), "ARIMMS_PREVIEW_DONE") {
				completed = true
				stopDaemon(cmd, waitDone)
				break waitLoop
			}
		}
	}

	warnings := redactWarnings(tmpDir, stderr.String(), stdout.String())
	if !completed {
		if earlyExitErr != nil {
			return nil, warnings, fmt.Errorf("%w: preview collector rejected draft processor: %s", domain.ErrInvalidDraftYAML, strings.Join(warnings, "; "))
		}
		return nil, warnings, fmt.Errorf("%w: preview did not complete", domain.ErrPreviewFailed)
	}

	outBytes, err := os.ReadFile(outputPath)
	if err != nil {
		return nil, warnings, fmt.Errorf("%w: read preview output: %v", domain.ErrPreviewFailed, err)
	}
	if len(outBytes) > maxOutputBytes {
		return nil, warnings, fmt.Errorf("%w: preview output exceeds 256KB bound", domain.ErrPreviewFailed)
	}

	var parsed []json.RawMessage
	if err := json.Unmarshal(outBytes, &parsed); err != nil {
		return nil, warnings, fmt.Errorf("%w: parse preview output JSON: %v", domain.ErrPreviewFailed, err)
	}
	afterItems := make([]string, 0, len(parsed))
	for _, item := range parsed {
		afterItems = append(afterItems, string(item))
	}
	return afterItems, warnings, nil
}

func stopDaemon(cmd *exec.Cmd, waitDone <-chan struct{}) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Signal(os.Interrupt)
	select {
	case <-waitDone:
		return
	case <-time.After(150 * time.Millisecond):
		_ = cmd.Process.Kill()
		<-waitDone
	}
}

func encodeRawItemsArray(items []string) ([]byte, error) {
	raw := make([]json.RawMessage, 0, len(items))
	for _, item := range items {
		raw = append(raw, json.RawMessage(item))
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: encode preview input: %v", domain.ErrInvalidRequest, err)
	}
	return encoded, nil
}

func buildSyntheticPreviewYAML(signal, inputPath, outputPath, donePath string, draft validatedDraft) (string, error) {
	doc := map[string]any{
		"receivers": map[string]any{
			"arimms_preview_in": map[string]any{
				"input_path":       inputPath,
				"done_marker_path": donePath,
				"signal":           signal,
			},
		},
		"processors": draft.processorsAST,
		"exporters": map[string]any{
			"arimms_preview_out": map[string]any{
				"output_path": outputPath,
				"max_bytes":   maxOutputBytes,
			},
		},
		"service": map[string]any{
			"telemetry": map[string]any{
				"metrics": map[string]any{"level": "none"},
			},
			"pipelines": map[string]any{
				signal: map[string]any{
					"receivers":  []string{"arimms_preview_in"},
					"processors": draft.processorIDs,
					"exporters":  []string{"arimms_preview_out"},
				},
			},
		},
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return "", err
	}
	_ = enc.Close()
	return domain.NormalizeYAML(buf.String()), nil
}

func buildIsolatedPreviewEnv(envVarNames []string) []string {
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
		if name != "" {
			env = append(env, name+"=arimms-preview-placeholder")
		}
	}
	return env
}

func redactWarnings(tmpDir, stderrText, stdoutText string) []string {
	var out []string
	for _, src := range []string{stderrText, stdoutText} {
		for _, line := range strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || trimmed == "ARIMMS_PREVIEW_DONE" {
				continue
			}
			if !strings.Contains(strings.ToLower(trimmed), "warn") && !strings.Contains(strings.ToLower(trimmed), "error") {
				continue
			}
			trimmed = strings.ReplaceAll(trimmed, tmpDir, "<sandbox>")
			trimmed = domain.RedactText(trimmed)
			out = append(out, trimmed)
			if len(out) >= domain.MaxWarningsCount {
				return out
			}
		}
	}
	return out
}

type syncLimitedBuffer struct {
	mu    sync.Mutex
	limit int
	buf   bytes.Buffer
}

func newSyncLimitedBuffer(limit int) *syncLimitedBuffer {
	return &syncLimitedBuffer{limit: limit}
}

func (b *syncLimitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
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

func (b *syncLimitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
