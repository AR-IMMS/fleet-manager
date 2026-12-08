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
	Capture usecase.CaptureSnapshotUseCase
	Preview usecase.PreviewProcessorUseCase
}

// Handler implements fleetoperationsv1.OperationsServiceServer.
type Handler struct {
	fleetoperationsv1.UnimplementedOperationsServiceServer
	capture usecase.CaptureSnapshotUseCase
	preview usecase.PreviewProcessorUseCase
}

// NewHandler verifies required Operations dependencies before registration.
func NewHandler(deps Dependencies) (*Handler, error) {
	if deps.Capture.Client == nil {
		return nil, fmt.Errorf("operations CaptureSnapshot client is required")
	}
	if deps.Preview.Executor == nil {
		return nil, fmt.Errorf("operations PreviewProcessor executor is required")
	}
	return &Handler{capture: deps.Capture, preview: deps.Preview}, nil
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
