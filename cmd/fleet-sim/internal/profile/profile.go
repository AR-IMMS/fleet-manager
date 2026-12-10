// Package profile generates deterministic or mixed simulated Agent metadata
// matching the OpAMP attributes and component inventory expected by fleet-manager.
package profile

import (
	"crypto/sha256"
	"fmt"
	"math/rand"
	"sort"

	"github.com/open-telemetry/opamp-go/protobufs"
)

// Preset controls how simulated Agent attributes are distributed across nodes.
const (
	PresetMixed          = "mixed"
	PresetLinuxOnly      = "linux-only"
	PresetPolicyConflict = "policy-conflict"
)

// AgentProfile describes one simulated Agent's host identity and tags.
type AgentProfile struct {
	Index          int
	Hostname       string
	OS             string
	Arch           string
	Env            string
	Rack           string
	Role           string
	Tags           map[string]string
	ServiceName    string
	ServiceVersion string
}

var (
	envs  = []string{"prod", "staging", "dev"}
	racks = []string{"rack-a", "rack-b", "rack-c"}
	roles = []string{"web", "db", "worker"}
)

// Generate constructs an AgentProfile for the zero-based node index using preset.
func Generate(index int, preset string, rng *rand.Rand) AgentProfile {
	osName := "linux"
	if preset == PresetMixed || preset == "" {
		roll := index % 10
		if rng != nil {
			roll = rng.Intn(10)
		}
		if roll >= 7 {
			osName = "windows"
		}
	}

	env := envs[index%len(envs)]
	rack := racks[index%len(racks)]
	role := roles[(index/len(racks))%len(roles)]
	if preset == PresetPolicyConflict {
		env = "prod"
		rack = "rack-a"
		role = "web"
	}

	return AgentProfile{
		Index:    index,
		Hostname: fmt.Sprintf("sim-node-%03d", index+1),
		OS:       osName,
		Arch:     "amd64",
		Env:      env,
		Rack:     rack,
		Role:     role,
		Tags: map[string]string{
			"rack": rack,
			"role": role,
			"sim":  "true",
		},
		ServiceName:    "ar-imms-otelcol",
		ServiceVersion: "0.1.0",
	}
}

// BuildAgentDescription builds the OpAMP AgentDescription matching fleet-manager observations.
func BuildAgentDescription(p AgentProfile) *protobufs.AgentDescription {
	nonIdentifying := []*protobufs.KeyValue{
		stringKV("service.name", p.ServiceName),
		stringKV("service.version", p.ServiceVersion),
		stringKV("host.name", p.Hostname),
		stringKV("os.type", p.OS),
		stringKV("host.arch", p.Arch),
		stringKV("deployment.environment.name", p.Env),
	}

	tagKeys := make([]string, 0, len(p.Tags))
	for k := range p.Tags {
		tagKeys = append(tagKeys, k)
	}
	sort.Strings(tagKeys)
	for _, k := range tagKeys {
		nonIdentifying = append(nonIdentifying, stringKV("arimms.tag."+k, p.Tags[k]))
	}

	return &protobufs.AgentDescription{
		NonIdentifyingAttributes: nonIdentifying,
	}
}

// BuildAvailableComponents builds a complete ComponentInventory compatible with
// fleet-manager's catalog.v0.1.0.json and Raw YAML compatibility checks.
func BuildAvailableComponents() *protobufs.AvailableComponents {
	receivers := []string{"docker_stats", "dockerstats", "host_metrics", "hostmetrics", "nop", "otlp", "postgresql", "prometheus", "redis"}
	processors := []string{"batch", "memory_limiter", "memorylimiter", "resource", "attributes", "transform"}
	exporters := []string{"debug", "nop", "otlp", "otlp_grpc", "otlphttp", "otlp_http"}
	extensions := []string{"bearertokenauth", "health_check", "healthcheck", "opamp"}

	sum := sha256.Sum256([]byte("fleet-sim-components-v0.1.0"))
	return &protobufs.AvailableComponents{
		Hash: sum[:],
		Components: map[string]*protobufs.ComponentDetails{
			"receivers":  componentDetails(receivers),
			"processors": componentDetails(processors),
			"exporters":  componentDetails(exporters),
			"extensions": componentDetails(extensions),
			"connectors": {SubComponentMap: map[string]*protobufs.ComponentDetails{}},
		},
	}
}

func componentDetails(names []string) *protobufs.ComponentDetails {
	sub := make(map[string]*protobufs.ComponentDetails, len(names))
	for _, name := range names {
		sub[name] = &protobufs.ComponentDetails{}
	}
	return &protobufs.ComponentDetails{SubComponentMap: sub}
}

func stringKV(key, value string) *protobufs.KeyValue {
	return &protobufs.KeyValue{
		Key:   key,
		Value: &protobufs.AnyValue{Value: &protobufs.AnyValue_StringValue{StringValue: value}},
	}
}
