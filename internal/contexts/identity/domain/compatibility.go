package domain

import (
	"maps"
	"slices"
	"sort"
	"strings"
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
	if o.Description.ConfiguredEnvKeys != nil {
		o.Description.ConfiguredEnvKeys = slices.Clone(o.Description.ConfiguredEnvKeys)
	}
	if o.Description.IPAddresses != nil {
		o.Description.IPAddresses = slices.Clone(o.Description.IPAddresses)
	}
	return o
}

// CheckMissingEnvVars returns deduplicated, sorted required env variable names missing from configured.
// Agent-reserved variables (OTEL_GATEWAY_ENDPOINT and AR_IMMS_*) are never reported as missing.
func CheckMissingEnvVars(configured, required []string) []string {
	if len(required) == 0 {
		return nil
	}
	present := make(map[string]struct{}, len(configured))
	for _, k := range configured {
		if trimmed := strings.TrimSpace(k); trimmed != "" {
			present[trimmed] = struct{}{}
		}
	}
	seenMissing := make(map[string]struct{}, len(required))
	var missing []string
	for _, raw := range required {
		k := strings.TrimSpace(raw)
		if k == "" || k == "OTEL_GATEWAY_ENDPOINT" || strings.HasPrefix(k, "AR_IMMS_") {
			continue
		}
		if _, ok := present[k]; ok {
			continue
		}
		if _, dup := seenMissing[k]; dup {
			continue
		}
		seenMissing[k] = struct{}{}
		missing = append(missing, k)
	}
	sort.Strings(missing)
	return missing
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
