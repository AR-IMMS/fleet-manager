package domain

import "time"

// Description contains only selected, bounded, reported resource attributes.
// These values are evidence, never proof of Agent identity or Node placement.
type Description struct {
	ServiceName       string
	ServiceVersion    string
	Hostname          string
	OS                string
	OSVersion         string `bson:"os_version,omitempty"`
	Architecture      string
	Vendor            string   `bson:"vendor,omitempty"`
	SerialNumber      string   `bson:"serial_number,omitempty"`
	PrimaryIP         string   `bson:"primary_ip,omitempty"`
	IPAddresses       []string `bson:"ip_addresses,omitempty"`
	Env               string
	HostTags          map[string]string
	ConfiguredEnvKeys []string
}

// OnlineConnectivityWindow is the freshness window used to derive ONLINE vs OFFLINE
// connectivity from persisted identity_agents.last_seen_at timestamps.
const OnlineConnectivityWindow = 90 * time.Second

// IsOnlineAt computes derived connectivity from last_seen_at against now.
func IsOnlineAt(lastSeenAt, now time.Time) bool {
	if lastSeenAt.IsZero() {
		return false
	}
	return now.UTC().Sub(lastSeenAt.UTC()) < OnlineConnectivityWindow
}

// AgentRuntimeSnapshot carries persisted identity + observation state for an Agent.
type AgentRuntimeSnapshot struct {
	AgentID      AgentID
	EnrollmentID string
	Active       bool
	LastSeenAt   time.Time
	Observation  Observation
	Discovery    *AgentDiscovery
}

// LiveAgentDescriptor captures bounded live session attributes and config hashes for downstream evaluation.
type LiveAgentDescriptor struct {
	AgentID                AgentID
	EnrollmentID           string
	OS                     string
	Env                    string
	HostTags               map[string]string
	ComponentsComplete     bool
	EffectiveConfigHashHex string
	ReportedConfigHashHex  string
}

// ComponentHealthEntry is a normalized bounded entry from OpAMP Health.ComponentHealthMap.
type ComponentHealthEntry struct {
	ComponentID        string
	Kind               string
	Pipeline           string
	Status             string
	Healthy            bool
	LastError          string
	StatusTimeUnixNano uint64
}

// ComponentHealthSummary preserves normalized live OpAMP ComponentHealth details in memory.
type ComponentHealthSummary struct {
	Healthy            bool
	StartTimeUnixNano  uint64
	Status             string
	LastError          string
	StatusTimeUnixNano uint64
	Components         []ComponentHealthEntry
}

// Observation contains connection-scoped reported facts and per-field receipt
// times. Consumers must evaluate freshness and enrollment independently.
type Observation struct {
	Description            Description
	DescriptionAt          time.Time
	Components             ComponentInventory
	Health                 string
	HealthAt               time.Time
	HealthDetail           ComponentHealthSummary
	RemoteConfigStatus     string
	RemoteConfigStatusAt   time.Time
	EffectiveConfigSeenAt  time.Time
	EffectiveConfigHashHex string
	ReportedConfigHashHex  string
	AdvertisedCapabilities uint64
	CapabilitiesAt         time.Time
	Sequence               uint64
	ReceivedAt             time.Time
}
