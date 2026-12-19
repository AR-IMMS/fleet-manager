package opamp

import (
	"crypto/sha256"
	"encoding/hex"
	"net/netip"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/session"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"github.com/open-telemetry/opamp-go/protobufs"
)

const (
	maxRemoteConfigErrorRunes = 512
	maxEnvKeysAttributeBytes  = 4096
	maxConfiguredEnvKeys      = 256
)

var (
	bearerRedactPattern = regexp.MustCompile(`(?i)\b(bearer|basic|token)\s+[A-Za-z0-9._~+/=-]+`)
	kvSecretRedactPat   = regexp.MustCompile(`(?i)\b(password|passwd|secret|token|api[_-]?key|access[_-]?key|client[_-]?secret)=([^\s,;]+)`)
	envVarKeyPattern    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// normalizeReport translates only bounded, selected status evidence. Never copy
// raw config, error messages, arbitrary attributes, or secret-bearing protobufs.
func normalizeReport(message *protobufs.AgentToServer) session.Report {
	report := session.Report{Sequence: message.GetSequenceNum(), Capabilities: message.GetCapabilities(), EffectiveConfigPresent: message.GetEffectiveConfig() != nil}
	if eff := message.GetEffectiveConfig(); eff != nil {
		report.EffectiveConfigHashHex = hashEffectiveConfig(eff)
	}
	if components := message.GetAvailableComponents(); components != nil {
		report.Components = normalizeComponents(components)
	}
	if description := message.GetAgentDescription(); description != nil {
		normalized := session.Description{}
		const maxHostTags = 32
		// An attribute appearing more than once is ambiguous; do not prefer either.
		seen := map[string]bool{}
		for _, attrs := range [][]*protobufs.KeyValue{description.GetIdentifyingAttributes(), description.GetNonIdentifyingAttributes()} {
			for _, attr := range attrs {
				if attr == nil {
					continue
				}
				key := attr.GetKey()
				var target *string
				switch key {
				case "service.name":
					target = &normalized.ServiceName
				case "service.version":
					target = &normalized.ServiceVersion
				case "host.name":
					target = &normalized.Hostname
				case "os.type":
					target = &normalized.OS
				case "os.description":
					target = &normalized.OSVersion
				case "host.arch":
					target = &normalized.Architecture
				case "host.vendor":
					target = &normalized.Vendor
				case "host.serial_number":
					target = &normalized.SerialNumber
				case "host.ip":
					if seen[key] {
						normalized.PrimaryIP = ""
						normalized.IPAddresses = nil
						continue
					}
					seen[key] = true
					if value := attr.GetValue(); value != nil {
						normalized.PrimaryIP, normalized.IPAddresses = parseHostIPs(value.GetStringValue())
					}
					continue
				case "deployment.environment.name", "deployment.environment", "env":
					target = &normalized.Env
				case "arimms.env_keys":
					if seen[key] {
						normalized.ConfiguredEnvKeys = nil
						continue
					}
					seen[key] = true
					if value := attr.GetValue(); value != nil {
						normalized.ConfiguredEnvKeys = parseConfiguredEnvKeys(value.GetStringValue())
					}
					continue
				default:
					if tagKey, ok := extractHostTagKey(key); ok {
						if normalized.HostTags == nil {
							normalized.HostTags = make(map[string]string)
						}
						if seen["tag:"+tagKey] {
							delete(normalized.HostTags, tagKey)
							continue
						}
						seen["tag:"+tagKey] = true
						if len(normalized.HostTags) < maxHostTags {
							if value := attr.GetValue(); value != nil {
								if clean := boundedAttribute(value.GetStringValue()); clean != "" {
									normalized.HostTags[tagKey] = clean
								}
							}
						}
					}
					continue
				}
				if seen[key] {
					*target = ""
					continue
				}
				seen[key] = true
				if value := attr.GetValue(); value != nil {
					*target = boundedAttribute(value.GetStringValue())
				}
			}
		}
		report.Description = &normalized
	}
	if health := message.GetHealth(); health != nil {
		healthy := health.GetHealthy()
		report.Healthy = &healthy
		detail := normalizeHealth(health)
		report.HealthDetail = &detail
	}
	if config := message.GetRemoteConfigStatus(); config != nil {
		status := "UNKNOWN"
		switch config.GetStatus() {
		case protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLYING:
			status = "APPLYING"
		case protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED:
			status = "APPLIED"
		case protobufs.RemoteConfigStatuses_RemoteConfigStatuses_FAILED:
			status = "FAILED"
		}
		report.RemoteConfigStatus = &status
		if len(config.GetLastRemoteConfigHash()) > 0 {
			report.RemoteConfigHashHex = hex.EncodeToString(config.GetLastRemoteConfigHash())
		}
		if errMsg := config.GetErrorMessage(); errMsg != "" {
			report.RemoteConfigError = sanitizeRemoteError(errMsg)
		}
	}
	return report
}

func hashEffectiveConfig(eff *protobufs.EffectiveConfig) string {
	cfgMap := eff.GetConfigMap().GetConfigMap()
	if len(cfgMap) == 0 {
		return ""
	}
	keys := make([]string, 0, len(cfgMap))
	for k := range cfgMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	var nonEmpty bool
	for _, k := range keys {
		obj := cfgMap[k]
		if obj == nil || len(obj.GetBody()) == 0 {
			continue
		}
		nonEmpty = true
		_, _ = h.Write([]byte(k))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write(obj.GetBody())
		_, _ = h.Write([]byte{0})
	}
	if !nonEmpty {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

func sanitizeRemoteError(raw string) string {
	clean := strings.TrimSpace(raw)
	clean = bearerRedactPattern.ReplaceAllString(clean, "$1 [REDACTED]")
	clean = kvSecretRedactPat.ReplaceAllString(clean, "$1=[REDACTED]")
	clean = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, clean)
	if !utf8.ValidString(clean) {
		clean = strings.ToValidUTF8(clean, "?")
	}
	runes := []rune(clean)
	if len(runes) > maxRemoteConfigErrorRunes {
		clean = string(runes[:maxRemoteConfigErrorRunes])
	}
	return strings.TrimSpace(clean)
}

func boundedAttribute(value string) string {
	if len(value) > 256 || !utf8.ValidString(value) {
		return ""
	}
	for _, c := range value {
		if unicode.IsControl(c) {
			return ""
		}
	}
	return strings.TrimSpace(value)
}

func parseConfiguredEnvKeys(raw string) []string {
	if len(raw) == 0 || len(raw) > maxEnvKeysAttributeBytes || !utf8.ValidString(raw) {
		return nil
	}
	for _, c := range raw {
		if unicode.IsControl(c) {
			return nil
		}
	}
	parts := strings.Split(raw, ",")
	seen := make(map[string]struct{}, len(parts))
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		k := strings.TrimSpace(p)
		if k == "" || !envVarKeyPattern.MatchString(k) {
			continue
		}
		if k == "OTEL_GATEWAY_ENDPOINT" || strings.HasPrefix(k, "AR_IMMS_") {
			continue
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, k)
		if len(out) >= maxConfiguredEnvKeys {
			break
		}
	}
	sort.Strings(out)
	return out
}

func normalizeHealth(health *protobufs.ComponentHealth) domain.ComponentHealthSummary {
	summary := domain.ComponentHealthSummary{
		Healthy:            health.GetHealthy(),
		StartTimeUnixNano:  health.GetStartTimeUnixNano(),
		Status:             boundedAttribute(health.GetStatus()),
		LastError:          sanitizeRemoteError(health.GetLastError()),
		StatusTimeUnixNano: health.GetStatusTimeUnixNano(),
	}
	const maxHealthEntries = 256
	const maxHealthDepth = 4
	flattenComponentHealth(health.GetComponentHealthMap(), "", 0, maxHealthDepth, maxHealthEntries, &summary.Components)
	sort.Slice(summary.Components, func(i, j int) bool {
		if summary.Components[i].Kind != summary.Components[j].Kind {
			return summary.Components[i].Kind < summary.Components[j].Kind
		}
		if summary.Components[i].ComponentID != summary.Components[j].ComponentID {
			return summary.Components[i].ComponentID < summary.Components[j].ComponentID
		}
		return summary.Components[i].Pipeline < summary.Components[j].Pipeline
	})
	return summary
}

func flattenComponentHealth(
	m map[string]*protobufs.ComponentHealth,
	pipelineName string,
	depth, maxDepth, maxEntries int,
	out *[]domain.ComponentHealthEntry,
) {
	if len(m) == 0 || depth > maxDepth || len(*out) >= maxEntries {
		return
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if len(*out) >= maxEntries {
			return
		}
		sub := m[k]
		if sub == nil {
			continue
		}
		nextPipeline := pipelineName
		if strings.HasPrefix(k, "pipeline:") {
			nextPipeline = strings.TrimPrefix(k, "pipeline:")
		}
		if len(sub.GetComponentHealthMap()) > 0 && depth < maxDepth {
			flattenComponentHealth(sub.GetComponentHealthMap(), nextPipeline, depth+1, maxDepth, maxEntries, out)
			continue
		}
		kind, compID := parseHealthKeyKindAndID(k)
		st := boundedAttribute(sub.GetStatus())
		if st == "" {
			if sub.GetHealthy() {
				st = "HEALTHY"
			} else {
				st = "UNHEALTHY"
			}
		}
		*out = append(*out, domain.ComponentHealthEntry{
			ComponentID:        compID,
			Kind:               kind,
			Pipeline:           nextPipeline,
			Status:             st,
			Healthy:            sub.GetHealthy(),
			LastError:          sanitizeRemoteError(sub.GetLastError()),
			StatusTimeUnixNano: sub.GetStatusTimeUnixNano(),
		})
	}
}

func parseHealthKeyKindAndID(key string) (kind, compID string) {
	clean := boundedAttribute(key)
	if k, rest, ok := strings.Cut(clean, ":"); ok && (k == "receiver" || k == "processor" || k == "exporter" || k == "extension" || k == "connector") {
		return k, rest
	}
	if k, rest, ok := strings.Cut(clean, "/"); ok && (k == "receiver" || k == "processor" || k == "exporter" || k == "extension" || k == "connector") {
		return k, rest
	}
	return "component", clean
}

func extractHostTagKey(attrKey string) (string, bool) {
	for _, prefix := range []string{"host.tag.", "host_tags.", "arimms.tag.", "tag."} {
		if strings.HasPrefix(attrKey, prefix) {
			suffix := boundedAttribute(strings.TrimPrefix(attrKey, prefix))
			if suffix != "" {
				return suffix, true
			}
		}
	}
	return "", false
}

func parseHostIPs(raw string) (string, []string) {
	const maxHostIPs = 8
	if strings.TrimSpace(raw) == "" {
		return "", nil
	}
	seen := make(map[netip.Addr]struct{})
	var ipv4s []string
	var ipv6s []string
	for _, part := range strings.Split(raw, ",") {
		clean := strings.TrimSpace(part)
		if clean == "" {
			continue
		}
		addr, err := netip.ParseAddr(clean)
		if err != nil {
			continue
		}
		addr = addr.Unmap()
		if !addr.IsValid() || addr.IsLoopback() || addr.IsUnspecified() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() {
			continue
		}
		if _, dup := seen[addr]; dup {
			continue
		}
		seen[addr] = struct{}{}
		if addr.Is4() {
			ipv4s = append(ipv4s, addr.String())
		} else {
			ipv6s = append(ipv6s, addr.String())
		}
		if len(ipv4s)+len(ipv6s) >= maxHostIPs {
			break
		}
	}
	ordered := make([]string, 0, len(ipv4s)+len(ipv6s))
	ordered = append(ordered, ipv4s...)
	ordered = append(ordered, ipv6s...)
	if len(ordered) == 0 {
		return "", nil
	}
	return ordered[0], ordered
}
