package domain

import "time"

const (
	LifecycleActive = "ACTIVE"
	LifecycleStale  = "STALE"
)

// StaleAgentRecord captures an agent transitioned to STALE by the sweeper.
type StaleAgentRecord struct {
	AgentID    string     `json:"agent_id"`
	LastSeenAt *time.Time `json:"last_seen_at,omitempty"`
	StaleSince time.Time  `json:"stale_since"`
}
