package profile

import (
	"math/rand"
	"testing"
)

func TestGeneratePresets(t *testing.T) {
	t.Run("linux-only", func(t *testing.T) {
		for i := range 10 {
			p := Generate(i, PresetLinuxOnly, rand.New(rand.NewSource(42)))
			if p.OS != "linux" {
				t.Fatalf("expected linux OS, got %q", p.OS)
			}
			if p.Tags["sim"] != "true" {
				t.Fatalf("expected sim=true tag, got %+v", p.Tags)
			}
		}
	})

	t.Run("policy-conflict", func(t *testing.T) {
		p := Generate(5, PresetPolicyConflict, nil)
		if p.Env != "prod" || p.Rack != "rack-a" || p.Role != "web" {
			t.Fatalf("unexpected policy-conflict profile: %+v", p)
		}
	})

	t.Run("mixed deterministic", func(t *testing.T) {
		p1 := Generate(3, PresetMixed, nil)
		if p1.Hostname != "sim-node-004" {
			t.Fatalf("hostname = %q, want sim-node-004", p1.Hostname)
		}
		if p1.OS != "linux" && p1.OS != "windows" {
			t.Fatalf("unexpected OS %q", p1.OS)
		}
	})
}

func TestBuildAgentDescriptionAndComponents(t *testing.T) {
	p := Generate(0, PresetLinuxOnly, nil)
	desc := BuildAgentDescription(p)
	if len(desc.GetNonIdentifyingAttributes()) < 8 {
		t.Fatalf("expected >=8 non-identifying attributes, got %d", len(desc.GetNonIdentifyingAttributes()))
	}

	comps := BuildAvailableComponents()
	if len(comps.GetHash()) == 0 {
		t.Fatal("expected non-empty component hash")
	}
	for _, group := range []string{"receivers", "processors", "exporters", "extensions", "connectors"} {
		if comps.GetComponents()[group] == nil {
			t.Fatalf("missing required component group %q", group)
		}
	}
	if _, ok := comps.GetComponents()["receivers"].GetSubComponentMap()["host_metrics"]; !ok {
		t.Fatal("expected host_metrics in receivers")
	}
}
