package grpc

import (
	"context"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/session"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	fleetidentityv1 "github.com/AR-IMMS/fleet-manager/internal/gen/fleet/identity/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	capReportsStatus         uint64 = 0x1
	capReportsEffectiveCfg   uint64 = 0x4
	capAcceptsCustomMessages uint64 = 0x8000
)

// RuntimeHandler exposes read-only AgentRuntimeService inspection over mTLS gRPC.
type RuntimeHandler struct {
	fleetidentityv1.UnimplementedAgentRuntimeServiceServer
	sessions *session.Registry
	now      func() time.Time
}

// NewRuntimeHandler constructs an AgentRuntimeService handler backed by live OpAMP session evidence.
func NewRuntimeHandler(sessions *session.Registry) *RuntimeHandler {
	return &RuntimeHandler{
		sessions: sessions,
		now:      func() time.Time { return time.Now().UTC() },
	}
}

// Register binds AgentRuntimeService onto registrar.
func (h *RuntimeHandler) Register(registrar grpc.ServiceRegistrar) {
	fleetidentityv1.RegisterAgentRuntimeServiceServer(registrar, h)
}

// GetAgentRuntime returns live process-local runtime metadata, capabilities, and AvailableComponents.
func (h *RuntimeHandler) GetAgentRuntime(_ context.Context, req *fleetidentityv1.GetAgentRuntimeRequest) (*fleetidentityv1.GetAgentRuntimeResponse, error) {
	if h.sessions == nil {
		return nil, status.Error(codes.Unavailable, "runtime session registry is unavailable")
	}
	if req == nil || strings.TrimSpace(req.GetAgentId()) == "" {
		return nil, invalidArgument("agent_id is required")
	}
	id, err := domain.ParseAgentID(req.GetAgentId())
	if err != nil {
		return nil, invalidArgument("agent_id must be a canonical lowercase UUID")
	}

	enrollmentID, online := h.sessions.CurrentEnrollmentID(id)
	if !online {
		return &fleetidentityv1.GetAgentRuntimeResponse{
			AgentId: id.String(),
			Live:    false,
		}, nil
	}
	obs, ok := h.sessions.GetObservation(id, enrollmentID)
	if !ok {
		return &fleetidentityv1.GetAgentRuntimeResponse{
			AgentId: id.String(),
			Live:    false,
		}, nil
	}

	items := make([]*fleetidentityv1.RuntimeComponentRef, 0, len(obs.Components.Items))
	for _, item := range obs.Components.Items {
		items = append(items, &fleetidentityv1.RuntimeComponentRef{
			Kind: item.Kind,
			Type: item.Type,
		})
	}
	var reportedAt *timestamppb.Timestamp
	if !obs.Components.ReportedAt.IsZero() {
		reportedAt = timestamppb.New(obs.Components.ReportedAt)
	}
	return &fleetidentityv1.GetAgentRuntimeResponse{
		AgentId:                id.String(),
		Live:                   true,
		Os:                     obs.Description.OS,
		Env:                    obs.Description.Env,
		ServiceName:            obs.Description.ServiceName,
		ServiceVersion:         obs.Description.ServiceVersion,
		AdvertisedCapabilities: decodeCapabilityNames(obs.AdvertisedCapabilities),
		AvailableComponents: &fleetidentityv1.RuntimeComponentInventory{
			Hash:       obs.Components.Hash,
			Complete:   obs.Components.Complete,
			Items:      items,
			ReportedAt: reportedAt,
		},
		HostTags: obs.Description.HostTags,
	}, nil
}

// CheckCompatibility verifies live Agent capabilities and AvailableComponents against required references.
func (h *RuntimeHandler) CheckCompatibility(_ context.Context, req *fleetidentityv1.CheckCompatibilityRequest) (*fleetidentityv1.CheckCompatibilityResponse, error) {
	if h.sessions == nil {
		return nil, status.Error(codes.Unavailable, "runtime session registry is unavailable")
	}
	if req == nil || strings.TrimSpace(req.GetAgentId()) == "" {
		return nil, invalidArgument("agent_id is required")
	}
	id, err := domain.ParseAgentID(req.GetAgentId())
	if err != nil {
		return nil, invalidArgument("agent_id must be a canonical lowercase UUID")
	}

	refs := make([]domain.ComponentRef, 0, len(req.GetRequiredComponents()))
	for _, ref := range req.GetRequiredComponents() {
		kind := strings.TrimSpace(ref.GetKind())
		typ := strings.TrimSpace(ref.GetType())
		if !isSupportedComponentKind(kind) || typ == "" {
			return nil, invalidArgument("required_components entries require valid kind and non-empty type")
		}
		refs = append(refs, domain.ComponentRef{Kind: kind, Type: typ})
	}

	enrollmentID, online := h.sessions.CurrentEnrollmentID(id)
	if !online {
		return &fleetidentityv1.CheckCompatibilityResponse{
			Compatible: false,
			Reason:     "RUNTIME_NOT_ELIGIBLE",
		}, nil
	}

	nowFn := h.now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	res := h.sessions.CheckCompatibility(id, enrollmentID, refs, nowFn())
	missing := make([]*fleetidentityv1.RuntimeComponentRef, 0, len(res.Missing))
	for _, m := range res.Missing {
		missing = append(missing, &fleetidentityv1.RuntimeComponentRef{
			Kind: m.Kind,
			Type: m.Type,
		})
	}
	return &fleetidentityv1.CheckCompatibilityResponse{
		Compatible: res.Compatible,
		Reason:     res.Reason,
		Missing:    missing,
	}, nil
}

func isSupportedComponentKind(kind string) bool {
	switch kind {
	case "receiver", "processor", "exporter", "extension", "connector":
		return true
	default:
		return false
	}
}

func decodeCapabilityNames(mask uint64) []string {
	type entry struct {
		bit  uint64
		name string
	}
	table := []entry{
		{bit: capReportsStatus, name: "ReportsStatus"},
		{bit: session.AcceptsRemoteConfig, name: "AcceptsRemoteConfig"},
		{bit: capReportsEffectiveCfg, name: "ReportsEffectiveConfig"},
		{bit: session.AcceptsRestartCommand, name: "AcceptsRestartCommand"},
		{bit: session.ReportsHealth, name: "ReportsHealth"},
		{bit: session.ReportsHeartbeat, name: "ReportsHeartbeat"},
		{bit: session.ReportsAvailableComponents, name: "ReportsAvailableComponents"},
		{bit: capAcceptsCustomMessages, name: "AcceptsCustomMessages"},
	}
	var out []string
	for _, item := range table {
		if mask&item.bit != 0 {
			out = append(out, item.name)
		}
	}
	return out
}
