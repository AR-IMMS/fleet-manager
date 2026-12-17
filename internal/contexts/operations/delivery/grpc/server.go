// Package grpc exposes OperationsService over the private mTLS gRPC server.
package grpc

import (
	"context"
	"fmt"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/domain"
	fleetoperationsv1 "github.com/AR-IMMS/fleet-manager/internal/gen/fleet/operations/v1"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Dependencies holds the Operations use cases required by gRPC.
type Dependencies struct {
	Capture      usecase.CaptureSnapshotUseCase
	Preview      usecase.PreviewProcessorUseCase
	Diagnostics  usecase.GetAgentDiagnosticsUseCase
	Restart      usecase.RestartCollectorUseCase
	RestartQuery usecase.GetRestartOperationUseCase
}

// Handler implements fleetoperationsv1.OperationsServiceServer.
type Handler struct {
	fleetoperationsv1.UnimplementedOperationsServiceServer
	capture      usecase.CaptureSnapshotUseCase
	preview      usecase.PreviewProcessorUseCase
	diagnostics  usecase.GetAgentDiagnosticsUseCase
	restart      usecase.RestartCollectorUseCase
	restartQuery usecase.GetRestartOperationUseCase
}

// NewHandler verifies required Operations dependencies before registration.
func NewHandler(deps Dependencies) (*Handler, error) {
	if deps.Capture.Client == nil {
		return nil, fmt.Errorf("operations CaptureSnapshot client is required")
	}
	if deps.Preview.Executor == nil {
		return nil, fmt.Errorf("operations PreviewProcessor executor is required")
	}
	if deps.Diagnostics.Client == nil {
		return nil, fmt.Errorf("operations GetAgentDiagnostics client is required")
	}
	if deps.Restart.Control == nil || deps.Restart.Store == nil {
		return nil, fmt.Errorf("operations RestartCollector control client and store are required")
	}
	if deps.RestartQuery.Store == nil {
		return nil, fmt.Errorf("operations GetRestartOperation store is required")
	}
	return &Handler{
		capture:      deps.Capture,
		preview:      deps.Preview,
		diagnostics:  deps.Diagnostics,
		restart:      deps.Restart,
		restartQuery: deps.RestartQuery,
	}, nil
}

// Register binds OperationsService onto registrar.
func (h *Handler) Register(registrar grpc.ServiceRegistrar) {
	fleetoperationsv1.RegisterOperationsServiceServer(registrar, h)
}

// CaptureSnapshot enforces actor metadata and requests bounded telemetry samples via OpAMP CustomMessage.
func (h *Handler) CaptureSnapshot(ctx context.Context, req *fleetoperationsv1.CaptureSnapshotRequest) (*fleetoperationsv1.CaptureSnapshotResponse, error) {
	actorID, err := requireActorID(ctx)
	if err != nil {
		return nil, err
	}
	if req == nil {
		return nil, mapError(fmt.Errorf("%w: request is required", domain.ErrInvalidRequest))
	}
	res, err := h.capture.Execute(ctx, usecase.CaptureSnapshotRequest{
		AgentID:          req.GetAgentId(),
		Pipeline:         req.GetPipeline(),
		MaxItems:         int(req.GetMaxItems()),
		TimeoutMS:        int(req.GetTimeoutMs()),
		ContinuousStream: req.GetContinuousStream(),
		PersistSamples:   req.GetPersistSamples(),
		ActorID:          actorID,
	})
	if err != nil {
		return nil, mapError(err)
	}
	return &fleetoperationsv1.CaptureSnapshotResponse{
		SnapshotId: res.SnapshotID,
		Signal:     res.Signal,
		ItemsJson:  res.ItemsJSON,
		Truncated:  res.Truncated,
		CapturedAt: timestamppb.New(res.CapturedAt),
	}, nil
}

// PreviewProcessor executes draft processor YAML in a zero-network ephemeral Collector sandbox.
func (h *Handler) PreviewProcessor(ctx context.Context, req *fleetoperationsv1.PreviewProcessorRequest) (*fleetoperationsv1.PreviewProcessorResponse, error) {
	actorID, err := requireActorID(ctx)
	if err != nil {
		return nil, err
	}
	if req == nil {
		return nil, mapError(fmt.Errorf("%w: request is required", domain.ErrInvalidRequest))
	}
	res, err := h.preview.Execute(ctx, usecase.PreviewProcessorRequest{
		Signal:             req.GetSignal(),
		SnapshotItemsJSON:  req.GetSnapshotItemsJson(),
		DraftProcessorYAML: req.GetDraftProcessorYaml(),
		MultiBatch:         req.GetMultiBatch(),
		ActorID:            actorID,
	})
	if err != nil {
		return nil, mapError(err)
	}
	return &fleetoperationsv1.PreviewProcessorResponse{
		BeforeJson: res.BeforeJSON,
		AfterJson:  res.AfterJSON,
		Warnings:   res.Warnings,
	}, nil
}

// GetAgentDiagnostics returns component-level health and 2-layer redacted bounded error logs.
func (h *Handler) GetAgentDiagnostics(ctx context.Context, req *fleetoperationsv1.GetAgentDiagnosticsRequest) (*fleetoperationsv1.GetAgentDiagnosticsResponse, error) {
	actorID, err := requireActorID(ctx)
	if err != nil {
		return nil, err
	}
	if req == nil {
		return nil, mapError(fmt.Errorf("%w: request is required", domain.ErrInvalidRequest))
	}
	res, err := h.diagnostics.Execute(ctx, usecase.GetAgentDiagnosticsRequest{
		AgentID:      req.GetAgentId(),
		MaxLogLines:  int(req.GetMaxLogLines()),
		TimeoutMS:    int(req.GetTimeoutMs()),
		FollowStream: req.GetFollowStream(),
		IncludePprof: req.GetIncludePprof(),
		RemoteShell:  req.GetRemoteShell(),
		ActorID:      actorID,
	})
	if err != nil {
		return nil, mapError(err)
	}
	comps := make([]*fleetoperationsv1.ComponentHealthStatus, len(res.ComponentsHealth))
	for i, c := range res.ComponentsHealth {
		comps[i] = &fleetoperationsv1.ComponentHealthStatus{
			ComponentId:        c.ComponentID,
			Kind:               c.Kind,
			Pipeline:           c.Pipeline,
			Status:             c.Status,
			Healthy:            c.Healthy,
			LastError:          c.LastError,
			StatusTimeUnixNano: c.StatusTimeUnixNano,
		}
	}
	return &fleetoperationsv1.GetAgentDiagnosticsResponse{
		AgentId:           res.AgentID,
		OverallHealthy:    res.OverallHealthy,
		StartTimeUnixNano: res.StartTimeUnixNano,
		ComponentsHealth:  comps,
		ErrorLogs:         res.ErrorLogs,
		Truncated:         res.Truncated,
		Redacted:          res.Redacted,
		CapturedAt:        timestamppb.New(res.CapturedAt),
	}, nil
}

// RestartCollector dispatches native OpAMP CommandType_Restart with cooldown & idempotency enforcement.
func (h *Handler) RestartCollector(ctx context.Context, req *fleetoperationsv1.RestartCollectorRequest) (*fleetoperationsv1.RestartCollectorResponse, error) {
	actorID, err := requireActorID(ctx)
	if err != nil {
		return nil, err
	}
	if req == nil {
		return nil, mapError(fmt.Errorf("%w: request is required", domain.ErrInvalidRequest))
	}
	op, err := h.restart.Execute(ctx, usecase.RestartCollectorRequest{
		AgentID:        req.GetAgentId(),
		IdempotencyKey: resolveIdempotencyKey(ctx, req.GetIdempotencyKey()),
		HostReboot:     req.GetHostReboot(),
		UpgradeBinary:  req.GetUpgradeBinary(),
		TargetVersion:  req.GetTargetVersion(),
		ActorID:        actorID,
	})
	if err != nil {
		return nil, mapError(err)
	}
	resp := &fleetoperationsv1.RestartCollectorResponse{
		OperationId:               op.OperationID,
		AgentId:                   op.AgentID,
		Status:                    string(op.Status),
		PreviousStartTimeUnixNano: op.PreviousStartTimeUnixNano,
		NewStartTimeUnixNano:      op.NewStartTimeUnixNano,
		RequestedAt:               timestamppb.New(op.RequestedAt),
		LastError:                 op.LastError,
		OperationType:             string(op.EffectiveType()),
		PackageName:               op.PackageName,
		PreviousVersion:           op.PreviousVersion,
		TargetVersion:             op.TargetVersion,
		NewVersion:                op.NewVersion,
		PackageStatus:             string(op.PackageStatus),
		RolledBack:                op.RolledBack,
	}
	if !op.VerifiedAt.IsZero() {
		resp.VerifiedAt = timestamppb.New(op.VerifiedAt)
	}
	return resp, nil
}

// GetRestartOperation polls restart verification state by operation_id.
func (h *Handler) GetRestartOperation(ctx context.Context, req *fleetoperationsv1.GetRestartOperationRequest) (*fleetoperationsv1.GetRestartOperationResponse, error) {
	if _, err := requireActorID(ctx); err != nil {
		return nil, err
	}
	if req == nil {
		return nil, mapError(fmt.Errorf("%w: request is required", domain.ErrInvalidRequest))
	}
	op, err := h.restartQuery.Execute(ctx, req.GetOperationId())
	if err != nil {
		return nil, mapError(err)
	}
	resp := &fleetoperationsv1.GetRestartOperationResponse{
		OperationId:               op.OperationID,
		AgentId:                   op.AgentID,
		Status:                    string(op.Status),
		PreviousStartTimeUnixNano: op.PreviousStartTimeUnixNano,
		NewStartTimeUnixNano:      op.NewStartTimeUnixNano,
		RequestedAt:               timestamppb.New(op.RequestedAt),
		LastError:                 op.LastError,
		OperationType:             string(op.EffectiveType()),
		PackageName:               op.PackageName,
		PreviousVersion:           op.PreviousVersion,
		TargetVersion:             op.TargetVersion,
		NewVersion:                op.NewVersion,
		PackageStatus:             string(op.PackageStatus),
		RolledBack:                op.RolledBack,
	}
	if !op.VerifiedAt.IsZero() {
		resp.VerifiedAt = timestamppb.New(op.VerifiedAt)
	}
	return resp, nil
}
