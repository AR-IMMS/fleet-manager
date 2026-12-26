package domain

import (
	"errors"
	"testing"

	"github.com/AR-IMMS/fleet-manager/internal/shared/brancherr"
)

func TestComposerIDsAndClones(t *testing.T) {
	c1 := ComposerComponent{Type: "otlp_http"}
	if got := c1.ID(); got != "otlp_http" {
		t.Fatalf("expected otlp_http, got %q", got)
	}
	c2 := ComposerComponent{
		Type:   "otlp_http",
		Name:   "primary",
		Config: map[string]any{"headers": map[string]any{"Authorization": "Bearer ${env:OTLP_TOKEN}"}},
	}
	if got := c2.ID(); got != "otlp_http/primary" {
		t.Fatalf("expected otlp_http/primary, got %q", got)
	}
	c2Clone := c2.Clone()
	c2Clone.Config["headers"].(map[string]any)["Authorization"] = "mutated"
	if orig := c2.Config["headers"].(map[string]any)["Authorization"]; orig != "Bearer ${env:OTLP_TOKEN}" {
		t.Fatalf("expected clone isolation, original changed to %v", orig)
	}

	p1 := ComposerPipeline{Signal: SignalMetrics, Receivers: []string{"host_metrics"}}
	if got := p1.ID(); got != "metrics" {
		t.Fatalf("expected metrics, got %q", got)
	}
	p2 := ComposerPipeline{Signal: SignalMetrics, Name: "infra", Receivers: []string{"host_metrics"}}
	if got := p2.ID(); got != "metrics/infra" {
		t.Fatalf("expected metrics/infra, got %q", got)
	}
	p2Clone := p2.Clone()
	p2Clone.Receivers[0] = "mutated"
	if p2.Receivers[0] != "host_metrics" {
		t.Fatalf("expected pipeline clone isolation")
	}

	comp := CatalogComponent{
		Kind:             KindReceiver,
		Type:             "host_metrics",
		SupportedSignals: []string{SignalMetrics, SignalLogs},
	}
	compClone := comp.Clone()
	compClone.SupportedSignals[0] = "traces"
	if comp.SupportedSignals[0] != SignalMetrics {
		t.Fatalf("expected catalog component clone isolation")
	}

	tmpl := IntegrationTemplate{
		TemplateID:         "host-metrics-otlp",
		RequiredComponents: []ComponentRef{{Kind: KindReceiver, Type: "host_metrics"}},
	}
	tmplClone := tmpl.Clone()
	tmplClone.RequiredComponents[0].Type = "changed"
	if tmpl.RequiredComponents[0].Type != "host_metrics" {
		t.Fatalf("expected template clone isolation")
	}
}

func TestValidateSignal(t *testing.T) {
	for _, valid := range []string{SignalTraces, SignalMetrics, SignalLogs} {
		if !ValidateSignal(valid) {
			t.Fatalf("expected signal %q to be valid", valid)
		}
	}
	for _, invalid := range []string{"", "metrics/extra", "events", "TRACES"} {
		if ValidateSignal(invalid) {
			t.Fatalf("expected signal %q to be invalid", invalid)
		}
	}
}

func TestValidateStack(t *testing.T) {
	for _, valid := range []string{StackRedis, StackPostgreSQL, StackMongoDB, StackDocker, StackHost, StackApplication} {
		if !ValidateStack(valid) {
			t.Fatalf("expected stack %q to be valid", valid)
		}
	}
	for _, invalid := range []string{"", "mysql", "MONGODB", "postgres"} {
		if ValidateStack(invalid) {
			t.Fatalf("expected stack %q to be invalid", invalid)
		}
	}
}

func TestCatalogBranchErrors(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		kind     brancherr.Kind
		reason   string
		tag      string
		fallback string
		wrapped  error
	}{
		{
			name:   "live template inheritance",
			err:    ErrLiveTemplateInheritance(),
			kind:   brancherr.KindDeferred,
			reason: "LIVE_TEMPLATE_INHERITANCE_DEFERRED",
			tag:    "BRANCH[G03-P01-LiveTemplateInheritance]",
		},
		{
			name:   "arbitrary contrib component",
			err:    ErrArbitraryContribComponent(KindReceiver, "kafka"),
			kind:   brancherr.KindDeferred,
			reason: "ARBITRARY_COMPONENT_DEFERRED",
			tag:    "BRANCH[G03-P01-ArbitraryContribComponentCatalog]",
		},
		{
			name:   "two way yaml sync",
			err:    ErrTwoWayYAMLToJSONSync(),
			kind:   brancherr.KindDeferred,
			reason: "TWO_WAY_YAML_SYNC_DEFERRED",
			tag:    "BRANCH[G03-P02-TwoWayYAMLToJSONSync]",
		},
		{
			name:     "fallback to raw yaml",
			err:      ErrFallbackToRawYAML("unsupported key connectors"),
			kind:     brancherr.KindSafeFallback,
			reason:   "COMPOSER_SCHEMA_EXCEEDED",
			tag:      "BRANCH[G03-P02-FallbackToRawYAML]",
			fallback: "USE_RAW_YAML_EDITOR",
			wrapped:  ErrInvalidConfig,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var be *brancherr.BranchError
			if !errors.As(tc.err, &be) || be == nil {
				t.Fatalf("expected *brancherr.BranchError, got %T (%v)", tc.err, tc.err)
			}
			if be.Kind != tc.kind {
				t.Fatalf("expected kind %q, got %q", tc.kind, be.Kind)
			}
			if be.Reason != tc.reason {
				t.Fatalf("expected reason %q, got %q", tc.reason, be.Reason)
			}
			if be.Tag != tc.tag {
				t.Fatalf("expected tag %q, got %q", tc.tag, be.Tag)
			}
			if be.Fallback != tc.fallback {
				t.Fatalf("expected fallback %q, got %q", tc.fallback, be.Fallback)
			}
			if tc.wrapped != nil && !errors.Is(tc.err, tc.wrapped) {
				t.Fatalf("expected error to wrap %v", tc.wrapped)
			}
		})
	}

	_, err := DecompileYAMLToComposerJSON("receivers:\n  nop:\n")
	var be *brancherr.BranchError
	if !errors.As(err, &be) || be.Tag != "BRANCH[G03-P02-TwoWayYAMLToJSONSync]" {
		t.Fatalf("expected DecompileYAMLToComposerJSON to return BRANCH[G03-P02-TwoWayYAMLToJSONSync], got %v", err)
	}
}
