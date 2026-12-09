package domain

import (
	"maps"
	"slices"
	"time"
)

// ComponentRef identifies a Collector factory, not a configured instance.
type ComponentRef struct {
	Kind string
	Type string
}

// ComponentInventory is bounded, normalized runtime evidence. Hash is the
// opaque OpAMP component hash encoded as hex, not a binary digest.
type ComponentInventory struct {
	Hash       string
	Items      []ComponentRef
	Complete   bool
	ReportedAt time.Time
}

func (o Observation) Clone() Observation {
	o.Components.Items = slices.Clone(o.Components.Items)
	o.HealthDetail.Components = slices.Clone(o.HealthDetail.Components)
	if o.Description.HostTags != nil {
		o.Description.HostTags = maps.Clone(o.Description.HostTags)
	}
	return o
}

type CompatibilityResult struct {
	Compatible bool
	Reason     string
	Missing    []ComponentRef
}

func (i ComponentInventory) Check(required []ComponentRef) CompatibilityResult {
	if !i.Complete {
		return CompatibilityResult{Reason: "INCOMPLETE_COMPONENTS"}
	}
	var missing []ComponentRef
	for _, ref := range required {
		if !slices.Contains(i.Items, ref) {
			missing = append(missing, ref)
		}
	}
	if len(missing) != 0 {
		return CompatibilityResult{Reason: "MISSING_COMPONENTS", Missing: missing}
	}
	return CompatibilityResult{Compatible: true, Reason: "COMPATIBLE"}
}
