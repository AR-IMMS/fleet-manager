// Package chaos implements configurable failure, disconnect churn, and drift
// injection policies for fleet-sim.
package chaos

import (
	"fmt"
	"math"
	"math/rand"
	"time"
)

const (
	defaultOfflineInterval = 30 * time.Second
	defaultOfflineDuration = 5 * time.Second
)

// Config controls chaos injection behavior across simulated Agents.
type Config struct {
	FailRate        float64
	OfflineRate     float64
	OfflineInterval time.Duration
	OfflineDuration time.Duration
	DriftInterval   time.Duration
	SpikeNode       string
}

// Validate checks bounds on chaos rates and durations.
func (c Config) Validate() error {
	if c.FailRate < 0 || c.FailRate > 1 || math.IsNaN(c.FailRate) {
		return fmt.Errorf("--fail-rate must be between 0.0 and 1.0")
	}
	if c.OfflineRate < 0 || c.OfflineRate > 1 || math.IsNaN(c.OfflineRate) {
		return fmt.Errorf("--offline-rate must be between 0.0 and 1.0")
	}
	if c.DriftInterval < 0 {
		return fmt.Errorf("--drift-interval must not be negative")
	}
	return nil
}

// Normalized returns a copy with safe defaults applied for offline churn intervals.
func (c Config) Normalized() Config {
	if c.OfflineInterval <= 0 {
		c.OfflineInterval = defaultOfflineInterval
	}
	if c.OfflineDuration <= 0 {
		c.OfflineDuration = defaultOfflineDuration
	}
	return c
}

// ShouldFailApply samples whether a $REMOTE_CONFIG apply should report FAILED.
func (c Config) ShouldFailApply(rng *rand.Rand) bool {
	if c.FailRate <= 0 {
		return false
	}
	if c.FailRate >= 1 {
		return true
	}
	if rng == nil {
		return false
	}
	return rng.Float64() < c.FailRate
}

// IsOfflineEligible determines whether node index participates in periodic disconnect churn.
func (c Config) IsOfflineEligible(index, total int) bool {
	if c.OfflineRate <= 0 || total <= 0 || index < 0 || index >= total {
		return false
	}
	if c.OfflineRate >= 1 {
		return true
	}
	cutoff := int(math.Round(c.OfflineRate * float64(total)))
	if cutoff < 1 {
		cutoff = 1
	}
	return index < cutoff
}
