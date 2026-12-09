package opamp

import (
	"encoding/hex"
	"regexp"
	"sort"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"github.com/open-telemetry/opamp-go/protobufs"
)

const maxReportedComponents = 512

var componentTypePattern = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]{0,127}$`)

// The Collector reports category -> component type -> details. Ignore metadata
// entirely. An invalid full map cannot be mistaken for a matching hash-only report.
func normalizeComponents(message *protobufs.AvailableComponents) *domain.ComponentInventory {
	result := &domain.ComponentInventory{}
	hash := message.GetHash()
	if len(hash) == 0 || len(hash) > 64 {
		return result
	}
	result.Hash = hex.EncodeToString(hash)
	groups := message.GetComponents()
	if len(groups) == 0 {
		return result
	}
	kinds := map[string]string{"receivers": "receiver", "processors": "processor", "exporters": "exporter", "extensions": "extension", "connectors": "connector"}
	if len(groups) > 32 {
		return &domain.ComponentInventory{}
	}
	for group, kind := range kinds {
		details := groups[group]
		if details == nil {
			return &domain.ComponentInventory{}
		}
		for name, child := range details.GetSubComponentMap() {
			if len(result.Items) >= maxReportedComponents || child == nil || !componentTypePattern.MatchString(name) {
				return &domain.ComponentInventory{}
			}
			result.Items = append(result.Items, domain.ComponentRef{Kind: kind, Type: name})
		}
	}
	if len(result.Items) == 0 {
		return &domain.ComponentInventory{}
	}
	sort.Slice(result.Items, func(i, j int) bool {
		a, b := result.Items[i], result.Items[j]
		if a.Kind == b.Kind {
			return a.Type < b.Type
		}
		return a.Kind < b.Kind
	})
	result.Complete = true
	return result
}
