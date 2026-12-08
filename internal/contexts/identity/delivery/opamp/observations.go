package opamp

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/session"
	"github.com/open-telemetry/opamp-go/protobufs"
)

const maxRemoteConfigErrorRunes = 512

var (
	bearerRedactPattern = regexp.MustCompile(`(?i)\b(bearer|basic|token)\s+[A-Za-z0-9._~+/=-]+`)
	kvSecretRedactPat   = regexp.MustCompile(`(?i)\b(password|passwd|secret|token|api[_-]?key|access[_-]?key|client[_-]?secret)=([^\s,;]+)`)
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
		// An attribute appearing more than once is ambiguous; do not prefer either.
		seen := map[string]bool{}
		for _, attrs := range [][]*protobufs.KeyValue{description.GetIdentifyingAttributes(), description.GetNonIdentifyingAttributes()} {
			for _, attr := range attrs {
				if attr == nil {
					continue
				}
				var target *string
				switch attr.GetKey() {
				case "service.name":
					target = &normalized.ServiceName
				case "service.version":
					target = &normalized.ServiceVersion
				case "host.name":
					target = &normalized.Hostname
				case "os.type":
					target = &normalized.OS
				case "host.arch":
					target = &normalized.Architecture
				default:
					continue
				}
				if seen[attr.GetKey()] {
					*target = ""
					continue
				}
				seen[attr.GetKey()] = true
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
