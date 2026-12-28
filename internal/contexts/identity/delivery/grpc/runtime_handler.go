package grpc

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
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
	reader   port.AgentRuntimeReader
	now      func() time.Time
}

// NewRuntimeHandler constructs an AgentRuntimeService handler backed by live OpAMP session evidence.
func NewRuntimeHandler(sessions *session.Registry) *RuntimeHandler {
	return &RuntimeHandler{
		sessions: sessions,
		now:      func() time.Time { return time.Now().UTC() },
	}
}

// NewRuntimeHandlerWithReader constructs an AgentRuntimeService handler backed by persisted
// MongoDB identity_agents observations with live hub fallback.
func NewRuntimeHandlerWithReader(sessions *session.Registry, reader port.AgentRuntimeReader) *RuntimeHandler {
	return &RuntimeHandler{
		sessions: sessions,
		reader:   reader,
		now:      func() time.Time { return time.Now().UTC() },
	}
}

// Register binds AgentRuntimeService onto registrar.
func (h *RuntimeHandler) Register(registrar grpc.ServiceRegistrar) {
	fleetidentityv1.RegisterAgentRuntimeServiceServer(registrar, h)
}

func (h *RuntimeHandler) currentNow() time.Time {
	if h.now != nil {
		return h.now().UTC()
	}
	return time.Now().UTC()
}

func (h *RuntimeHandler) loadRuntime(ctx context.Context, id domain.AgentID) (obs domain.Observation, disc *domain.AgentDiscovery, live bool, ok bool, err error) {
	now := h.currentNow()
	if h.reader != nil {
		snap, found, loadErr := h.reader.LoadAgentRuntime(ctx, id)
		if loadErr != nil {
			return domain.Observation{}, nil, false, false, status.Error(codes.Unavailable, "runtime storage is unavailable")
		}
		if !found || !snap.Active {
			return domain.Observation{}, nil, false, false, nil
		}
		obs = snap.Observation
		disc = snap.Discovery
		live = domain.IsOnlineAt(snap.LastSeenAt, now)
		if h.sessions != nil {
			if eid, online := h.sessions.CurrentEnrollmentID(id); online && eid == snap.EnrollmentID {
				live = true
				if ramObs, hasRAM := h.sessions.GetObservation(id, eid); hasRAM && ramObs.ReceivedAt.After(obs.ReceivedAt) {
					obs = ramObs
				}
			}
		}
		return obs, disc, live, true, nil
	}

	if h.sessions == nil {
		return domain.Observation{}, nil, false, false, status.Error(codes.Unavailable, "runtime session registry is unavailable")
	}
	enrollmentID, online := h.sessions.CurrentEnrollmentID(id)
	if !online {
		return domain.Observation{}, nil, false, false, nil
	}
	ramObs, hasObs := h.sessions.GetObservation(id, enrollmentID)
	if !hasObs {
		return domain.Observation{}, nil, false, false, nil
	}
	return ramObs, nil, true, true, nil
}

// GetAgentRuntime returns persisted runtime metadata, capabilities, and AvailableComponents
// along with derived ONLINE/OFFLINE connectivity (last_seen_at < 90s).
func (h *RuntimeHandler) GetAgentRuntime(ctx context.Context, req *fleetidentityv1.GetAgentRuntimeRequest) (*fleetidentityv1.GetAgentRuntimeResponse, error) {
	if h.reader == nil && h.sessions == nil {
		return nil, status.Error(codes.Unavailable, "runtime session registry is unavailable")
	}
	if req == nil || strings.TrimSpace(req.GetAgentId()) == "" {
		return nil, invalidArgument("agent_id is required")
	}
	id, err := domain.ParseAgentID(req.GetAgentId())
	if err != nil {
		return nil, invalidArgument("agent_id must be a canonical lowercase UUID")
	}

	obs, disc, live, ok, err := h.loadRuntime(ctx, id)
	if err != nil {
		return nil, err
	}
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
	resp := &fleetidentityv1.GetAgentRuntimeResponse{
		AgentId:                id.String(),
		Live:                   live,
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
		HostTags:          obs.Description.HostTags,
		ConfiguredEnvKeys: slices.Clone(obs.Description.ConfiguredEnvKeys),
		CpuArch:           obs.Description.Architecture,
		OsVersion:         obs.Description.OSVersion,
		Vendor:            obs.Description.Vendor,
		SerialNumber:      obs.Description.SerialNumber,
		PrimaryIp:         obs.Description.PrimaryIP,
		IpAddresses:       slices.Clone(obs.Description.IPAddresses),
		Hostname:          obs.Description.Hostname,
	}
	if disc != nil {
		resp.DockerAccess = disc.DockerAccess
		if !disc.ScannedAt.IsZero() {
			resp.DiscoveryScannedAt = timestamppb.New(disc.ScannedAt.UTC())
		}
		resp.DetectedStacks = make([]*fleetidentityv1.DetectedStackInfo, 0, len(disc.DetectedStacks))
		for _, s := range disc.DetectedStacks {
			ports := make([]int32, 0, len(s.Ports))
			for _, p := range s.Ports {
				ports = append(ports, int32(p))
			}
			resp.DetectedStacks = append(resp.DetectedStacks, &fleetidentityv1.DetectedStackInfo{
				Stack:         s.Stack,
				Supported:     s.Supported,
				Source:        s.Source,
				Confidence:    s.Confidence,
				Name:          s.Name,
				Image:         s.Image,
				ContainerName: s.ContainerName,
				EndpointHint:  s.EndpointHint,
				Ports:         ports,
			})
		}
		resp.RecommendedTemplates = make([]*fleetidentityv1.RecommendedTemplateRef, 0, len(disc.RecommendedTemplates))
		for _, t := range disc.RecommendedTemplates {
			resp.RecommendedTemplates = append(resp.RecommendedTemplates, &fleetidentityv1.RecommendedTemplateRef{
				TemplateId: t.TemplateID,
				Name:       t.Name,
				Stack:      t.Stack,
				Signal:     t.Signal,
			})
		}
	}
	return resp, nil
}

// CheckCompatibility verifies Agent capabilities and AvailableComponents against required references.
func (h *RuntimeHandler) CheckCompatibility(ctx context.Context, req *fleetidentityv1.CheckCompatibilityRequest) (*fleetidentityv1.CheckCompatibilityResponse, error) {
	if h.reader == nil && h.sessions == nil {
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

	if h.reader != nil {
		obs, _, live, ok, loadErr := h.loadRuntime(ctx, id)
		if loadErr != nil {
			return nil, loadErr
		}
		if !ok || !live ||
			obs.Description.ServiceName == "" ||
			obs.Description.ServiceVersion == "" ||
			(obs.Description.OS != "linux" && obs.Description.OS != "windows") ||
			obs.AdvertisedCapabilities&session.ReportsAvailableComponents == 0 ||
			obs.AdvertisedCapabilities&session.AcceptsRemoteConfig == 0 {
			return &fleetidentityv1.CheckCompatibilityResponse{
				Compatible: false,
				Reason:     "RUNTIME_NOT_ELIGIBLE",
			}, nil
		}
		res := obs.Components.Check(refs)
		return finishCompatibilityResponse(res, obs.Description.ConfiguredEnvKeys, req.GetRequiredEnvVars()), nil
	}

	enrollmentID, online := h.sessions.CurrentEnrollmentID(id)
	if !online {
		return &fleetidentityv1.CheckCompatibilityResponse{
			Compatible: false,
			Reason:     "RUNTIME_NOT_ELIGIBLE",
		}, nil
	}

	res := h.sessions.CheckCompatibility(id, enrollmentID, refs, h.currentNow())
	var configuredEnv []string
	if obs, hasObs := h.sessions.GetObservation(id, enrollmentID); hasObs {
		configuredEnv = obs.Description.ConfiguredEnvKeys
	}
	return finishCompatibilityResponse(res, configuredEnv, req.GetRequiredEnvVars()), nil
}

func finishCompatibilityResponse(res domain.CompatibilityResult, configuredEnv, requiredEnv []string) *fleetidentityv1.CheckCompatibilityResponse {
	missing := make([]*fleetidentityv1.RuntimeComponentRef, 0, len(res.Missing))
	for _, m := range res.Missing {
		missing = append(missing, &fleetidentityv1.RuntimeComponentRef{
			Kind: m.Kind,
			Type: m.Type,
		})
	}
	if !res.Compatible {
		return &fleetidentityv1.CheckCompatibilityResponse{
			Compatible: false,
			Reason:     res.Reason,
			Missing:    missing,
		}
	}
	if missingEnv := domain.CheckMissingEnvVars(configuredEnv, requiredEnv); len(missingEnv) > 0 {
		return &fleetidentityv1.CheckCompatibilityResponse{
			Compatible:     false,
			Reason:         "MISSING_ENV_VARS",
			MissingEnvVars: missingEnv,
		}
	}
	return &fleetidentityv1.CheckCompatibilityResponse{
		Compatible: true,
		Reason:     res.Reason,
		Missing:    missing,
	}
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
