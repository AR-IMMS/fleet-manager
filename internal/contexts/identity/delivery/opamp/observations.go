package opamp

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/session"
	"github.com/open-telemetry/opamp-go/protobufs"
)

// normalizeReport translates only bounded, selected status evidence. Never copy
// raw config, error messages, arbitrary attributes, or secret-bearing protobufs.
func normalizeReport(message *protobufs.AgentToServer) session.Report {
	report := session.Report{Sequence: message.GetSequenceNum(), Capabilities: message.GetCapabilities(), EffectiveConfigPresent: message.GetEffectiveConfig() != nil}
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
	}
	return report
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
