package opamp

import (
	"slices"
	"strings"
	"testing"

	"github.com/open-telemetry/opamp-go/protobufs"
)

func stringAttribute(key, value string) *protobufs.KeyValue {
	return &protobufs.KeyValue{Key: key, Value: &protobufs.AnyValue{Value: &protobufs.AnyValue_StringValue{StringValue: value}}}
}

func TestNormalizeReportDropsRawAndAmbiguousFields(t *testing.T) {
	report := normalizeReport(&protobufs.AgentToServer{SequenceNum: 4, AgentDescription: &protobufs.AgentDescription{IdentifyingAttributes: []*protobufs.KeyValue{stringAttribute("service.name", "collector"), stringAttribute("host.name", "worker"), stringAttribute("token", "secret"), stringAttribute("service.version", strings.Repeat("a", 257))}, NonIdentifyingAttributes: []*protobufs.KeyValue{stringAttribute("host.name", "other"), stringAttribute("os.type", "windows")}}, Health: &protobufs.ComponentHealth{Healthy: false, LastError: "secret error"}})
	if report.Sequence != 4 || report.Description == nil || report.Description.ServiceName != "collector" || report.Description.OS != "windows" || report.Description.Hostname != "" || report.Description.ServiceVersion != "" || report.Healthy == nil || *report.Healthy {
		t.Fatal("unexpected normalized evidence")
	}
	if omitted := normalizeReport(&protobufs.AgentToServer{}); omitted.Description != nil || omitted.Healthy != nil || omitted.RemoteConfigStatus != nil || omitted.EffectiveConfigPresent {
		t.Fatal("omitted fields were fabricated")
	}
}

func TestNormalizeReportParsesAndSanitizesConfiguredEnvKeys(t *testing.T) {
	rep := normalizeReport(&protobufs.AgentToServer{
		SequenceNum: 1,
		AgentDescription: &protobufs.AgentDescription{
			NonIdentifyingAttributes: []*protobufs.KeyValue{
				stringAttribute("arimms.env_keys", "REDIS_PASSWORD, BAD-KEY, OTEL_GATEWAY_ENDPOINT, AR_IMMS_INTERNAL, API_KEY, REDIS_PASSWORD"),
			},
		},
	})
	want := []string{"API_KEY", "REDIS_PASSWORD"}
	if rep.Description == nil || !slices.Equal(rep.Description.ConfiguredEnvKeys, want) {
		t.Fatalf("ConfiguredEnvKeys = %v, want %v", rep.Description.ConfiguredEnvKeys, want)
	}

	dup := normalizeReport(&protobufs.AgentToServer{
		SequenceNum: 2,
		AgentDescription: &protobufs.AgentDescription{
			IdentifyingAttributes:    []*protobufs.KeyValue{stringAttribute("arimms.env_keys", "API_KEY")},
			NonIdentifyingAttributes: []*protobufs.KeyValue{stringAttribute("arimms.env_keys", "OTHER_KEY")},
		},
	})
	if dup.Description != nil && len(dup.Description.ConfiguredEnvKeys) != 0 {
		t.Fatalf("expected duplicate arimms.env_keys to fail closed, got %v", dup.Description.ConfiguredEnvKeys)
	}
}
