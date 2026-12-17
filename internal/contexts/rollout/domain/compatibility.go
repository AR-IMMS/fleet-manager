package domain

import (
	"sort"
	"strings"
)

// CheckMissingEnvVars returns deduplicated, sorted required environment variable
// names missing from configured. Reserved variables (OTEL_GATEWAY_ENDPOINT and
// AR_IMMS_*) are excluded because telemetry-agent manages them automatically.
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
	seen := make(map[string]struct{}, len(required))
	var missing []string
	for _, raw := range required {
		k := strings.TrimSpace(raw)
		if k == "" || k == "OTEL_GATEWAY_ENDPOINT" || strings.HasPrefix(k, "AR_IMMS_") {
			continue
		}
		if _, ok := present[k]; ok {
			continue
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		missing = append(missing, k)
	}
	sort.Strings(missing)
	return missing
}
