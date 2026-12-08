package domain

import (
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/AR-IMMS/fleet-manager/internal/shared/brancherr"
)

const (
	// DiagnosticsCapability is the reverse-FQDN OpAMP custom capability for G06-P01.
	DiagnosticsCapability = "io.arimms.diagnostics.v1"
	// DiagnosticsRequestType is the OpAMP CustomMessage request type.
	DiagnosticsRequestType = "diagnostics_request"
	// DiagnosticsResponseType is the OpAMP CustomMessage response type.
	DiagnosticsResponseType = "diagnostics_response"

	// MaxDiagnosticLogLines caps returned error log lines per diagnostics query.
	MaxDiagnosticLogLines = 200
	// DefaultDiagnosticLogLines is used when max_log_lines is omitted.
	DefaultDiagnosticLogLines = 100
	// MaxDiagnosticBytes bounds total serialized error log bytes returned by Fleet.
	MaxDiagnosticBytes = 128 * 1024
)

var (
	// ErrAgentHealthyAndOfflineReuse uses ErrAgentOffline / ErrCapabilityUnsupported from snapshot domain too.
	ErrDiagnosticsFailed = errors.New("agent diagnostics request failed")
)

var (
	diagBearerPattern  = regexp.MustCompile(`(?i)\b(bearer|basic|token)\s+[A-Za-z0-9._~+/=-]{4,}`)
	diagKVSecretPat    = regexp.MustCompile(`(?i)\b(password|passwd|secret|token|api[_-]?key|access[_-]?key|client[_-]?secret|authorization|x[_-]?api[_-]?key|credential|bearer[_-]?token|dsn|connection[_-]?string)\s*([:=])\s*("[^"]*"|'[^']*'|[^\s,;}\]]+)`)
	diagURLPassPattern = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://[^/:@\s]+:)([^/@\s]+)(@)`)
	diagPEMKeyPattern  = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|$)`)
	diagJWTPattern     = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b`)
)

// ComponentHealth represents normalized status of one Collector component or pipeline unit.
type ComponentHealth struct {
	ComponentID        string
	Kind               string
	Pipeline           string
	Status             string
	Healthy            bool
	LastError          string
	StatusTimeUnixNano uint64
}

// DiagnosticsResult holds Fleet-validated component health and bounded Layer-2 redacted logs.
type DiagnosticsResult struct {
	AgentID           string
	OverallHealthy    bool
	StartTimeUnixNano uint64
	ComponentsHealth  []ComponentHealth
	ErrorLogs         []string
	Truncated         bool
	Redacted          bool
	CapturedAt        time.Time
}

// RedactText performs Layer 2 defense-in-depth secret redaction and control-character sanitization.
func RedactText(raw string) string {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return ""
	}
	if !utf8.ValidString(clean) {
		clean = strings.ToValidUTF8(clean, "?")
	}
	clean = diagPEMKeyPattern.ReplaceAllString(clean, "[REDACTED_PRIVATE_KEY]")
	clean = diagURLPassPattern.ReplaceAllString(clean, "${1}[REDACTED]${3}")
	clean = diagBearerPattern.ReplaceAllString(clean, "$1 [REDACTED]")
	clean = diagKVSecretPat.ReplaceAllString(clean, "${1}${2}[REDACTED]")
	clean = diagJWTPattern.ReplaceAllString(clean, "[REDACTED_JWT]")
	clean = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, clean)
	clean = strings.TrimSpace(clean)
	runes := []rune(clean)
	if len(runes) > 2048 {
		clean = string(runes[:2048]) + "..."
	}
	return clean
}

// BoundAndRedactLogs runs Layer 2 redaction over error log lines and enforces <=200 lines & <=128KB.
func BoundAndRedactLogs(lines []string, maxLines int) ([]string, bool) {
	if maxLines <= 0 || maxLines > MaxDiagnosticLogLines {
		maxLines = MaxDiagnosticLogLines
	}
	out := make([]string, 0, min(len(lines), maxLines))
	truncated := false
	for _, raw := range lines {
		clean := RedactText(raw)
		if clean == "" {
			continue
		}
		out = append(out, clean)
	}
	if len(out) > maxLines {
		out = out[len(out)-maxLines:]
		truncated = true
	}
	total := 0
	for _, l := range out {
		total += len(l) + 4
	}
	for len(out) > 0 && total > MaxDiagnosticBytes {
		total -= len(out[0]) + 4
		out = out[1:]
		truncated = true
	}
	return out, truncated
}

// BRANCH[G06-P01-FullAgentLogStreaming] rejects centralized log streaming outside bounded diagnostics.
func ErrFullAgentLogStreaming() error {
	return &brancherr.BranchError{
		Tag:      "BRANCH[G06-P01-FullAgentLogStreaming]",
		Kind:     brancherr.KindDeferred,
		Reason:   "DEFERRED_FULL_AGENT_LOG_STREAMING",
		Fallback: "Use bounded GetAgentDiagnostics (<=200 error log lines, <=128KB)",
		Message:  "continuous full-agent log streaming is deferred in v0.1",
	}
}

// BRANCH[G06-P01-RemoteShellAndPprof] rejects interactive shell or pprof dump requests.
func ErrRemoteShellAndPprof() error {
	return &brancherr.BranchError{
		Tag:      "BRANCH[G06-P01-RemoteShellAndPprof]",
		Kind:     brancherr.KindDeferred,
		Reason:   "DEFERRED_REMOTE_SHELL_AND_PPROF",
		Fallback: "Use GetAgentDiagnostics for component health and redacted error logs",
		Message:  "interactive remote shell and pprof profiling are deferred in v0.1",
	}
}
