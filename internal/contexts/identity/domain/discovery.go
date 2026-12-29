package domain

import (
	"errors"
	"slices"
	"strings"
	"time"
)

const (
	MaxDetectedStacks = 30
	MaxDiscoveryStr   = 128
)

var (
	// ErrInvalidDiscovery indicates a malformed host stack auto-discovery report.
	ErrInvalidDiscovery = errors.New("invalid agent discovery report")

	allowedDockerAccess = map[string]bool{
		"accessible":        true,
		"permission_denied": true,
		"unavailable":       true,
	}

	allowedDiscoveryStacks = map[string]bool{
		"postgresql": true,
		"mongodb":    true,
		"redis":      true,
		"mysql":      true,
		"nginx":      true,
		"kafka":      true,
		"clickhouse": true,
		"rabbitmq":   true,
		"docker":     true,
		"host":       true,
		"unknown":    true,
	}

	allowedDiscoverySources = map[string]bool{
		"docker_container": true,
		"host_process":     true,
		"systemd_unit":     true,
		"listening_port":   true,
		"config_hint":      true,
		"tcp_port":         true,
		"host_baseline":    true,
	}

	allowedDiscoveryConfidence = map[string]bool{
		"high":   true,
		"medium": true,
		"low":    true,
	}

	allowedDiscoveryRuntimeEnvs = map[string]bool{
		"":          true,
		"container": true,
		"systemd":   true,
		"host":      true,
	}
)

// DetectedStack describes one runtime stack or workload observed on a host.
type DetectedStack struct {
	Stack         string   `bson:"stack" json:"stack"`
	Supported     bool     `bson:"supported" json:"supported"`
	Source        string   `bson:"source" json:"source"`
	Confidence    string   `bson:"confidence" json:"confidence"`
	RuntimeEnv    string   `bson:"runtime_env,omitempty" json:"runtime_env,omitempty"`
	Signals       []string `bson:"signals,omitempty" json:"signals,omitempty"`
	RuleID        string   `bson:"rule_id,omitempty" json:"rule_id,omitempty"`
	Priority      int      `bson:"priority,omitempty" json:"priority,omitempty"`
	TemplateHint  string   `bson:"template_hint,omitempty" json:"template_hint,omitempty"`
	Name          string   `bson:"name,omitempty" json:"name,omitempty"`
	Image         string   `bson:"image,omitempty" json:"image,omitempty"`
	ContainerName string   `bson:"container_name,omitempty" json:"container_name,omitempty"`
	EndpointHint  string   `bson:"endpoint_hint,omitempty" json:"endpoint_hint,omitempty"`
	Ports         []int    `bson:"ports,omitempty" json:"ports,omitempty"`
}

// RecommendedTemplate matches a supported detected stack + agent OS to a catalog template.
type RecommendedTemplate struct {
	TemplateID string `bson:"template_id" json:"template_id"`
	Name       string `bson:"name" json:"name"`
	Stack      string `bson:"stack" json:"stack"`
	Signal     string `bson:"signal" json:"signal"`
}

// AgentDiscovery is the persisted secret-free host stack auto-discovery snapshot.
type AgentDiscovery struct {
	OS                   string                `bson:"os,omitempty" json:"os,omitempty"`
	DockerAccess         string                `bson:"docker_access" json:"docker_access"`
	DetectedStacks       []DetectedStack       `bson:"detected_stacks" json:"detected_stacks"`
	RecommendedTemplates []RecommendedTemplate `bson:"recommended_templates" json:"recommended_templates"`
	ScannedAt            time.Time             `bson:"scanned_at" json:"scanned_at"`
}

// Clone returns an independent copy of AgentDiscovery.
func (d *AgentDiscovery) Clone() *AgentDiscovery {
	if d == nil {
		return nil
	}
	stacks := make([]DetectedStack, len(d.DetectedStacks))
	for i, s := range d.DetectedStacks {
		s.Ports = slices.Clone(s.Ports)
		s.Signals = slices.Clone(s.Signals)
		stacks[i] = s
	}
	return &AgentDiscovery{
		OS:                   d.OS,
		DockerAccess:         d.DockerAccess,
		DetectedStacks:       stacks,
		RecommendedTemplates: slices.Clone(d.RecommendedTemplates),
		ScannedAt:            d.ScannedAt.UTC(),
	}
}

// NormalizeAndValidateDiscovery bounds and validates a raw discovery report.
func NormalizeAndValidateDiscovery(in AgentDiscovery, now time.Time) (AgentDiscovery, error) {
	access := strings.ToLower(strings.TrimSpace(in.DockerAccess))
	if !allowedDockerAccess[access] {
		return AgentDiscovery{}, ErrInvalidDiscovery
	}
	if len(in.DetectedStacks) > MaxDetectedStacks {
		return AgentDiscovery{}, ErrInvalidDiscovery
	}

	out := make([]DetectedStack, 0, len(in.DetectedStacks))
	for _, raw := range in.DetectedStacks {
		stack := strings.ToLower(strings.TrimSpace(raw.Stack))
		if !allowedDiscoveryStacks[stack] {
			return AgentDiscovery{}, ErrInvalidDiscovery
		}
		source := strings.ToLower(strings.TrimSpace(raw.Source))
		if !allowedDiscoverySources[source] {
			return AgentDiscovery{}, ErrInvalidDiscovery
		}
		confidence := strings.ToLower(strings.TrimSpace(raw.Confidence))
		if confidence == "" {
			confidence = "high"
		}
		if !allowedDiscoveryConfidence[confidence] {
			return AgentDiscovery{}, ErrInvalidDiscovery
		}
		runtimeEnv := strings.ToLower(strings.TrimSpace(raw.RuntimeEnv))
		if !allowedDiscoveryRuntimeEnvs[runtimeEnv] {
			return AgentDiscovery{}, ErrInvalidDiscovery
		}
		supported := raw.Supported && stack != "unknown"

		var ports []int
		for _, p := range raw.Ports {
			if p > 0 && p <= 65535 && len(ports) < 16 {
				ports = append(ports, p)
			}
		}
		var signals []string
		for _, sig := range raw.Signals {
			trimmed := boundDiscoveryStr(sig)
			if trimmed != "" && len(signals) < 16 {
				signals = append(signals, trimmed)
			}
		}
		priority := raw.Priority
		if priority < 0 {
			priority = 0
		} else if priority > 10000 {
			priority = 10000
		}

		out = append(out, DetectedStack{
			Stack:         stack,
			Supported:     supported,
			Source:        source,
			Confidence:    confidence,
			RuntimeEnv:    runtimeEnv,
			Signals:       signals,
			RuleID:        boundDiscoveryStr(raw.RuleID),
			Priority:      priority,
			TemplateHint:  boundDiscoveryStr(raw.TemplateHint),
			Name:          boundDiscoveryStr(raw.Name),
			Image:         boundDiscoveryStr(raw.Image),
			ContainerName: boundDiscoveryStr(raw.ContainerName),
			EndpointHint:  boundDiscoveryStr(raw.EndpointHint),
			Ports:         ports,
		})
	}

	scannedAt := in.ScannedAt.UTC()
	if scannedAt.IsZero() {
		scannedAt = now.UTC()
	}

	return AgentDiscovery{
		OS:                   normalizeDiscoveryOS(in.OS),
		DockerAccess:         access,
		DetectedStacks:       out,
		RecommendedTemplates: []RecommendedTemplate{},
		ScannedAt:            scannedAt,
	}, nil
}

func normalizeDiscoveryOS(raw string) string {
	lower := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case lower == "":
		return ""
	case strings.Contains(lower, "win"):
		return "windows"
	case strings.Contains(lower, "linux"):
		return "linux"
	case strings.Contains(lower, "darwin") || strings.Contains(lower, "mac"):
		return "darwin"
	default:
		return boundDiscoveryStr(lower)
	}
}

// SupportedStacks returns the unique sorted supported stack IDs in a discovery report.
func (d AgentDiscovery) SupportedStacks() []string {
	seen := make(map[string]bool)
	var out []string
	for _, s := range d.DetectedStacks {
		if s.Supported && s.Stack != "" && s.Stack != "unknown" && !seen[s.Stack] {
			seen[s.Stack] = true
			out = append(out, s.Stack)
		}
	}
	slices.Sort(out)
	return out
}

func boundDiscoveryStr(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > MaxDiscoveryStr {
		return s[:MaxDiscoveryStr]
	}
	return s
}
