package domain

import "errors"

// ErrInvalidAgentID indicates an Agent ID that is not a canonical lowercase UUID.
var ErrInvalidAgentID = errors.New("invalid agent ID")

// AgentID is the canonical lowercase 36-character UUID identifying a Fleet Agent.
type AgentID string

// ParseAgentID validates a canonical lowercase UUID without normalization.
func ParseAgentID(raw string) (AgentID, error) {
	if len(raw) != 36 || raw[8] != '-' || raw[13] != '-' || raw[18] != '-' || raw[23] != '-' {
		return "", ErrInvalidAgentID
	}
	for i := 0; i < len(raw); i++ {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			continue
		}
		c := raw[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return "", ErrInvalidAgentID
		}
	}
	return AgentID(raw), nil
}

// String returns the canonical UUID string.
func (id AgentID) String() string {
	return string(id)
}

// Valid reports whether id is a canonical lowercase UUID.
func (id AgentID) Valid() bool {
	_, err := ParseAgentID(string(id))
	return err == nil
}

// IsValidUUIDv4 reports whether raw is a canonical lowercase RFC 4122 v4 UUID.
func IsValidUUIDv4(raw string) bool {
	if _, err := ParseAgentID(raw); err != nil {
		return false
	}
	if raw[14] != '4' {
		return false
	}
	switch raw[19] {
	case '8', '9', 'a', 'b':
		return true
	default:
		return false
	}
}
