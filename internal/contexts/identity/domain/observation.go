package domain

import "time"

// Description contains only selected, bounded, reported resource attributes.
// These values are evidence, never proof of Agent identity or Node placement.
type Description struct {
	ServiceName    string
	ServiceVersion string
	Hostname       string
	OS             string
	Architecture   string
}

// Observation contains connection-scoped reported facts and per-field receipt
// times. Consumers must evaluate freshness and enrollment independently.
type Observation struct {
	Description            Description
	DescriptionAt          time.Time
	Health                 string
	HealthAt               time.Time
	RemoteConfigStatus     string
	RemoteConfigStatusAt   time.Time
	EffectiveConfigSeenAt  time.Time
	AdvertisedCapabilities uint64
	CapabilitiesAt         time.Time
	Sequence               uint64
	ReceivedAt             time.Time
}
