package session

import (
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// CheckCompatibility only uses live process-local evidence. Durable last-known
// observations are inventory information, never permission to deliver config.
// The eventual assignment path must recheck against its current delivery lease.
func (r *Registry) CheckCompatibility(id domain.AgentID, enrollment string, required []domain.ComponentRef, now time.Time) domain.CompatibilityResult {
	evidence, _ := r.currentEvidence(id, enrollment, now)
	o := evidence.Observation
	if !evidence.Live || o.Description.ServiceName == "" || o.Description.ServiceVersion == "" || (o.Description.OS != "linux" && o.Description.OS != "windows") || o.AdvertisedCapabilities&ReportsAvailableComponents == 0 || o.AdvertisedCapabilities&AcceptsRemoteConfig == 0 {
		return domain.CompatibilityResult{Reason: "RUNTIME_NOT_ELIGIBLE"}
	}
	return o.Components.Check(required)
}
