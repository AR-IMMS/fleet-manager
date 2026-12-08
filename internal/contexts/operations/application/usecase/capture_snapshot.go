package usecase

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/domain"
)

// CaptureSnapshotRequest specifies a bounded live telemetry sample request.
type CaptureSnapshotRequest struct {
	AgentID          string
	Pipeline         string
	MaxItems         int
	TimeoutMS        int
	ContinuousStream bool
	PersistSamples   bool
	ActorID          string
}

// CaptureSnapshotResult holds bounded OTLP JSON samples returned by the Collector.
type CaptureSnapshotResult struct {
	SnapshotID string
	Signal     string
	ItemsJSON  []string
	Truncated  bool
	CapturedAt time.Time
}

// CaptureSnapshotUseCase executes bounded synchronous snapshot captures over OpAMP CustomMessage.
type CaptureSnapshotUseCase struct {
	Client port.CustomMessageClient
	Now    func() time.Time
}

type agentCaptureRequest struct {
	CorrelationID string `json:"correlation_id"`
	Pipeline      string `json:"pipeline"`
	MaxItems      int    `json:"max_items"`
	MaxBytes      int    `json:"max_bytes"`
	TimeoutMS     int    `json:"timeout_ms"`
}

type agentCaptureResponse struct {
	CorrelationID string            `json:"correlation_id"`
	Signal        string            `json:"signal"`
	Items         []json.RawMessage `json:"items"`
	Truncated     bool              `json:"truncated"`
	Error         string            `json:"error"`
}

// Execute validates bounds, dispatches CustomMessage(io.arimms.snapshot.v1), and enforces response caps.
func (uc CaptureSnapshotUseCase) Execute(ctx context.Context, req CaptureSnapshotRequest) (CaptureSnapshotResult, error) {
	if ctx == nil {
		return CaptureSnapshotResult{}, fmt.Errorf("%w: context is required", domain.ErrInvalidRequest)
	}
	if req.ContinuousStream {
		return CaptureSnapshotResult{}, domain.ErrContinuousLiveTapStreaming()
	}
	if req.PersistSamples {
		return CaptureSnapshotResult{}, domain.ErrPersistentSampleReplay()
	}
	if uc.Client == nil {
		return CaptureSnapshotResult{}, fmt.Errorf("%w: custom message client is unavailable", domain.ErrPreviewUnavailable)
	}
	if err := domain.ValidateActorID(req.ActorID); err != nil {
		return CaptureSnapshotResult{}, err
	}
	if !domain.IsValidUUID(req.AgentID) {
		return CaptureSnapshotResult{}, fmt.Errorf("%w: agent_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	pipeline := strings.TrimSpace(req.Pipeline)
	if pipeline == "" {
		pipeline = "traces"
	}

	maxItems := req.MaxItems
	if maxItems <= 0 {
		maxItems = domain.DefaultSnapshotItems
	} else if maxItems > domain.MaxSnapshotItems {
		return CaptureSnapshotResult{}, fmt.Errorf("%w: max_items must be <= %d", domain.ErrInvalidRequest, domain.MaxSnapshotItems)
	}

	timeout := domain.DefaultSnapshotTimeout
	if req.TimeoutMS > 0 {
		timeout = time.Duration(req.TimeoutMS) * time.Millisecond
		if timeout > domain.MaxSnapshotTimeout {
			return CaptureSnapshotResult{}, fmt.Errorf("%w: timeout_ms must be <= %d", domain.ErrInvalidRequest, domain.MaxSnapshotTimeout.Milliseconds())
		}
		if timeout < domain.MinSnapshotTimeout {
			timeout = domain.MinSnapshotTimeout
		}
	}

	snapshotID, err := domain.NewSnapshotID()
	if err != nil {
		return CaptureSnapshotResult{}, err
	}
	payload, err := json.Marshal(agentCaptureRequest{
		CorrelationID: snapshotID,
		Pipeline:      pipeline,
		MaxItems:      maxItems,
		MaxBytes:      domain.MaxSnapshotBytes,
		TimeoutMS:     int(timeout.Milliseconds()),
	})
	if err != nil {
		return CaptureSnapshotResult{}, fmt.Errorf("encode snapshot request: %w", err)
	}

	callCtx, cancel := context.WithTimeout(ctx, timeout+2*time.Second)
	defer cancel()

	rawResp, err := uc.Client.SendCustomMessage(callCtx, req.AgentID, domain.SnapshotCapability, domain.SnapshotRequestType, snapshotID, payload)
	if err != nil {
		return CaptureSnapshotResult{}, err
	}
	if len(rawResp) > 256*1024 {
		return CaptureSnapshotResult{}, fmt.Errorf("%w: agent snapshot response exceeds 256KB bound", domain.ErrInvalidRequest)
	}

	var parsed agentCaptureResponse
	if err := json.Unmarshal(rawResp, &parsed); err != nil {
		return CaptureSnapshotResult{}, fmt.Errorf("%w: invalid snapshot response JSON", domain.ErrInvalidRequest)
	}
	if parsed.Error != "" {
		return CaptureSnapshotResult{}, fmt.Errorf("%w: agent capture error: %s", domain.ErrPreviewFailed, parsed.Error)
	}

	items := make([]string, 0, len(parsed.Items))
	totalBytes := 0
	truncated := parsed.Truncated
	for _, rawItem := range parsed.Items {
		if len(items) >= maxItems || totalBytes+len(rawItem) > domain.MaxSnapshotBytes {
			truncated = true
			break
		}
		totalBytes += len(rawItem)
		items = append(items, string(rawItem))
	}

	nowFn := uc.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return CaptureSnapshotResult{
		SnapshotID: snapshotID,
		Signal:     parsed.Signal,
		ItemsJSON:  items,
		Truncated:  truncated,
		CapturedAt: nowFn().UTC(),
	}, nil
}
