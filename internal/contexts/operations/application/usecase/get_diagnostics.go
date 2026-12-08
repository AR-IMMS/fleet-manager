package usecase

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/domain"
)

// GetAgentDiagnosticsRequest specifies a bounded component health and redacted error log query.
type GetAgentDiagnosticsRequest struct {
	AgentID      string
	MaxLogLines  int
	TimeoutMS    int
	FollowStream bool
	IncludePprof bool
	RemoteShell  bool
	ActorID      string
}

// GetAgentDiagnosticsUseCase collects Collector component health and 2-layer redacted error logs.
type GetAgentDiagnosticsUseCase struct {
	Client  port.CustomMessageClient
	Control port.AgentControlClient
	Now     func() time.Time
}

type agentDiagnosticsRequest struct {
	CorrelationID string `json:"correlation_id"`
	MaxLogLines   int    `json:"max_log_lines"`
	MaxBytes      int    `json:"max_bytes"`
}

type agentDiagnosticsResponse struct {
	CorrelationID     string                 `json:"correlation_id"`
	OverallHealthy    bool                   `json:"overall_healthy"`
	StartTimeUnixNano uint64                 `json:"start_time_unix_nano"`
	ComponentsHealth  []agentComponentHealth `json:"components_health"`
	ErrorLogs         []string               `json:"error_logs"`
	Truncated         bool                   `json:"truncated"`
	Redacted          bool                   `json:"redacted"`
	Error             string                 `json:"error"`
}

type agentComponentHealth struct {
	ComponentID        string `json:"component_id"`
	Kind               string `json:"kind"`
	Pipeline           string `json:"pipeline"`
	Status             string `json:"status"`
	Healthy            bool   `json:"healthy"`
	LastError          string `json:"last_error"`
	StatusTimeUnixNano uint64 `json:"status_time_unix_nano"`
}

// Execute validates branch/bound guards, queries io.arimms.diagnostics.v1, merges OpAMP health, and runs Layer 2 redaction.
func (uc GetAgentDiagnosticsUseCase) Execute(ctx context.Context, req GetAgentDiagnosticsRequest) (domain.DiagnosticsResult, error) {
	if ctx == nil {
		return domain.DiagnosticsResult{}, fmt.Errorf("%w: context is required", domain.ErrInvalidRequest)
	}
	if req.FollowStream {
		return domain.DiagnosticsResult{}, domain.ErrFullAgentLogStreaming()
	}
	if req.IncludePprof || req.RemoteShell {
		return domain.DiagnosticsResult{}, domain.ErrRemoteShellAndPprof()
	}
	if uc.Client == nil {
		return domain.DiagnosticsResult{}, fmt.Errorf("%w: diagnostics client is unavailable", domain.ErrPreviewUnavailable)
	}
	if err := domain.ValidateActorID(req.ActorID); err != nil {
		return domain.DiagnosticsResult{}, err
	}
	if !domain.IsValidUUID(req.AgentID) {
		return domain.DiagnosticsResult{}, fmt.Errorf("%w: agent_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}

	maxLines := req.MaxLogLines
	if maxLines <= 0 {
		maxLines = domain.DefaultDiagnosticLogLines
	} else if maxLines > domain.MaxDiagnosticLogLines {
		return domain.DiagnosticsResult{}, fmt.Errorf("%w: max_log_lines must be <= %d", domain.ErrInvalidRequest, domain.MaxDiagnosticLogLines)
	}

	timeout := domain.DefaultSnapshotTimeout
	if req.TimeoutMS > 0 {
		timeout = time.Duration(req.TimeoutMS) * time.Millisecond
		if timeout > domain.MaxSnapshotTimeout {
			return domain.DiagnosticsResult{}, fmt.Errorf("%w: timeout_ms must be <= %d", domain.ErrInvalidRequest, domain.MaxSnapshotTimeout.Milliseconds())
		}
		if timeout < domain.MinSnapshotTimeout {
			timeout = domain.MinSnapshotTimeout
		}
	}

	correlationID, err := domain.NewSnapshotID()
	if err != nil {
		return domain.DiagnosticsResult{}, err
	}
	payload, err := json.Marshal(agentDiagnosticsRequest{
		CorrelationID: correlationID,
		MaxLogLines:   maxLines,
		MaxBytes:      domain.MaxDiagnosticBytes,
	})
	if err != nil {
		return domain.DiagnosticsResult{}, fmt.Errorf("encode diagnostics request: %w", err)
	}

	callCtx, cancel := context.WithTimeout(ctx, timeout+2*time.Second)
	defer cancel()

	rawResp, err := uc.Client.SendCustomMessage(callCtx, req.AgentID, domain.DiagnosticsCapability, domain.DiagnosticsRequestType, correlationID, payload)
	if err != nil {
		return domain.DiagnosticsResult{}, err
	}
	if len(rawResp) > 256*1024 {
		return domain.DiagnosticsResult{}, fmt.Errorf("%w: agent diagnostics response exceeds 256KB bound", domain.ErrInvalidRequest)
	}

	var parsed agentDiagnosticsResponse
	if err := json.Unmarshal(rawResp, &parsed); err != nil {
		return domain.DiagnosticsResult{}, fmt.Errorf("%w: invalid diagnostics response JSON", domain.ErrInvalidRequest)
	}
	if parsed.Error != "" {
		return domain.DiagnosticsResult{}, fmt.Errorf("%w: %s", domain.ErrDiagnosticsFailed, domain.RedactText(parsed.Error))
	}

	liveSnap, hasLive := uc.liveHealth(req.AgentID)
	components := mergeHealthComponents(parsed.ComponentsHealth, liveSnap)
	startNano := parsed.StartTimeUnixNano
	overallHealthy := parsed.OverallHealthy
	if hasLive {
		if liveSnap.StartTimeUnixNano > 0 {
			startNano = liveSnap.StartTimeUnixNano
		}
		if !liveSnap.Healthy && liveSnap.Status != "" {
			overallHealthy = false
		}
	}
	for _, c := range components {
		if !c.Healthy {
			overallHealthy = false
			break
		}
	}

	redactedLogs, boundedTrunc := domain.BoundAndRedactLogs(parsed.ErrorLogs, maxLines)
	nowFn := uc.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}

	return domain.DiagnosticsResult{
		AgentID:           req.AgentID,
		OverallHealthy:    overallHealthy,
		StartTimeUnixNano: startNano,
		ComponentsHealth:  components,
		ErrorLogs:         redactedLogs,
		Truncated:         parsed.Truncated || boundedTrunc,
		Redacted:          true,
		CapturedAt:        nowFn().UTC(),
	}, nil
}

func (uc GetAgentDiagnosticsUseCase) liveHealth(agentID string) (port.AgentLiveHealth, bool) {
	if uc.Control == nil {
		return port.AgentLiveHealth{}, false
	}
	return uc.Control.LiveHealth(agentID)
}

func mergeHealthComponents(extItems []agentComponentHealth, liveSnap port.AgentLiveHealth) []domain.ComponentHealth {
	merged := make(map[string]domain.ComponentHealth, len(extItems)+len(liveSnap.Components))
	for _, c := range liveSnap.Components {
		key := strings.ToLower(c.Kind) + ":" + c.ComponentID + ":" + c.Pipeline
		c.LastError = domain.RedactText(c.LastError)
		merged[key] = c
	}
	for _, raw := range extItems {
		comp := domain.ComponentHealth{
			ComponentID:        domain.RedactText(raw.ComponentID),
			Kind:               strings.ToLower(domain.RedactText(raw.Kind)),
			Pipeline:           domain.RedactText(raw.Pipeline),
			Status:             domain.RedactText(raw.Status),
			Healthy:            raw.Healthy,
			LastError:          domain.RedactText(raw.LastError),
			StatusTimeUnixNano: raw.StatusTimeUnixNano,
		}
		key := comp.Kind + ":" + comp.ComponentID + ":" + comp.Pipeline
		if existing, ok := merged[key]; ok {
			if existing.StatusTimeUnixNano > comp.StatusTimeUnixNano && !existing.Healthy && comp.Healthy {
				continue
			}
			if comp.LastError == "" {
				comp.LastError = existing.LastError
			}
		}
		merged[key] = comp
	}

	out := make([]domain.ComponentHealth, 0, len(merged))
	for _, c := range merged {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		if out[i].ComponentID != out[j].ComponentID {
			return out[i].ComponentID < out[j].ComponentID
		}
		return out[i].Pipeline < out[j].Pipeline
	})
	return out
}
