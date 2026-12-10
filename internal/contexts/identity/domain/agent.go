package domain

import "time"

// Agent is the first-class Fleet identity resource independent of credentials,
// enrollment generations, protocol sessions, and Core asset associations.
type Agent struct {
	ID           AgentID
	RegisteredAt time.Time
}

// Validate checks that the Agent carries a valid canonical ID and registration time.
func (a Agent) Validate() error {
	if !a.ID.Valid() || a.RegisteredAt.IsZero() {
		return ErrEnrollmentConflict
	}
	return nil
}
