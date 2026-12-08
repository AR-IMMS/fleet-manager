package domain

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/AR-IMMS/fleet-manager/internal/shared/brancherr"
)

const (
	SignalTraces  = "traces"
	SignalMetrics = "metrics"
	SignalLogs    = "logs"

	ComposerSchemaVersionV1 = "v1"
)

// ErrTemplateNotFound indicates that a requested integration template ID does not exist.
var ErrTemplateNotFound = errors.New("configuration integration template not found")

// ValidateSignal reports whether signal is one of traces, metrics, or logs.
func ValidateSignal(signal string) bool {
	switch signal {
	case SignalTraces, SignalMetrics, SignalLogs:
		return true
	default:
		return false
	}
}

// CatalogComponent describes a curated Collector component available in ar-imms-otelcol.
type CatalogComponent struct {
	Kind              string
	Type              string
	DisplayName       string
	Description       string
	SupportedSignals  []string
	JSONSchema        string
	SupervisorManaged bool
}

// Clone returns an independent copy of CatalogComponent.
func (c CatalogComponent) Clone() CatalogComponent {
	c.SupportedSignals = slices.Clone(c.SupportedSignals)
	return c
}

// IntegrationTemplate defines a Copy-on-Create starter integration template.
type IntegrationTemplate struct {
	TemplateID         string
	Name               string
	Description        string
	ParamsSchemaJSON   string
	DraftTemplateJSON  string
	RequiredComponents []ComponentRef
}

// Clone returns an independent copy of IntegrationTemplate.
func (t IntegrationTemplate) Clone() IntegrationTemplate {
	t.RequiredComponents = slices.Clone(t.RequiredComponents)
	return t
}

// ComposerDocument models the 1-way declarative Composer JSON v1 document.
type ComposerDocument struct {
	SchemaVersion string              `json:"schema_version"`
	Extensions    []ComposerComponent `json:"extensions,omitempty"`
	Receivers     []ComposerComponent `json:"receivers,omitempty"`
	Processors    []ComposerComponent `json:"processors,omitempty"`
	Exporters     []ComposerComponent `json:"exporters,omitempty"`
	Pipelines     []ComposerPipeline  `json:"pipelines"`
}

// Clone returns a deep copy of ComposerDocument.
func (d ComposerDocument) Clone() ComposerDocument {
	return ComposerDocument{
		SchemaVersion: d.SchemaVersion,
		Extensions:    cloneComposerComponents(d.Extensions),
		Receivers:     cloneComposerComponents(d.Receivers),
		Processors:    cloneComposerComponents(d.Processors),
		Exporters:     cloneComposerComponents(d.Exporters),
		Pipelines:     cloneComposerPipelines(d.Pipelines),
	}
}

// ComposerComponent represents a single component declaration inside ComposerDocument.
type ComposerComponent struct {
	Type   string         `json:"type"`
	Name   string         `json:"name,omitempty"`
	Config map[string]any `json:"config,omitempty"`
}

// ID returns the canonical Collector component key ("type" or "type/name").
func (c ComposerComponent) ID() string {
	typ := strings.TrimSpace(c.Type)
	name := strings.TrimSpace(c.Name)
	if name == "" {
		return typ
	}
	return typ + "/" + name
}

// Clone returns a deep copy of ComposerComponent.
func (c ComposerComponent) Clone() ComposerComponent {
	c.Config = deepCloneMap(c.Config)
	return c
}

// ComposerPipeline represents a telemetry pipeline inside ComposerDocument.
type ComposerPipeline struct {
	Signal     string   `json:"signal"`
	Name       string   `json:"name,omitempty"`
	Receivers  []string `json:"receivers"`
	Processors []string `json:"processors,omitempty"`
	Exporters  []string `json:"exporters"`
}

// ID returns the canonical Collector pipeline key ("signal" or "signal/name").
func (p ComposerPipeline) ID() string {
	sig := strings.TrimSpace(p.Signal)
	name := strings.TrimSpace(p.Name)
	if name == "" {
		return sig
	}
	return sig + "/" + name
}

// Clone returns an independent copy of ComposerPipeline.
func (p ComposerPipeline) Clone() ComposerPipeline {
	p.Receivers = slices.Clone(p.Receivers)
	p.Processors = slices.Clone(p.Processors)
	p.Exporters = slices.Clone(p.Exporters)
	return p
}

// ErrLiveTemplateInheritance rejects live template inheritance in favor of Copy-on-Create snapshots.
func ErrLiveTemplateInheritance() error {
	// BRANCH[G03-P01-LiveTemplateInheritance]
	return brancherr.NewDeferred(
		"LIVE_TEMPLATE_INHERITANCE_DEFERRED",
		"BRANCH[G03-P01-LiveTemplateInheritance]",
		"live template inheritance is deferred in v0.1; templates use Copy-on-Create snapshots",
	)
}

// ErrArbitraryContribComponent rejects components outside the curated ar-imms-otelcol catalog.
func ErrArbitraryContribComponent(kind, typ string) error {
	// BRANCH[G03-P01-ArbitraryContribComponentCatalog]
	return brancherr.NewDeferred(
		"ARBITRARY_COMPONENT_DEFERRED",
		"BRANCH[G03-P01-ArbitraryContribComponentCatalog]",
		fmt.Sprintf("component %s/%s is not in the curated ar-imms-otelcol catalog", kind, typ),
	)
}

// ErrTwoWayYAMLToJSONSync rejects reverse compilation from raw YAML back into Composer JSON.
func ErrTwoWayYAMLToJSONSync() error {
	// BRANCH[G03-P02-TwoWayYAMLToJSONSync]
	return brancherr.NewDeferred(
		"TWO_WAY_YAML_SYNC_DEFERRED",
		"BRANCH[G03-P02-TwoWayYAMLToJSONSync]",
		"two-way YAML-to-Composer sync is deferred in v0.1; Composer is 1-way JSON to YAML",
	)
}

// ErrFallbackToRawYAML directs callers to the Raw YAML editor when a config exceeds Composer schema boundaries.
func ErrFallbackToRawYAML(detail string) error {
	// BRANCH[G03-P02-FallbackToRawYAML]
	msg := "configuration exceeds Composer v1 schema; use Raw YAML editor instead"
	if strings.TrimSpace(detail) != "" {
		msg = fmt.Sprintf("configuration exceeds Composer v1 schema (%s); use Raw YAML editor instead", strings.TrimSpace(detail))
	}
	return brancherr.NewSafeFallback(
		"COMPOSER_SCHEMA_EXCEEDED",
		"BRANCH[G03-P02-FallbackToRawYAML]",
		"USE_RAW_YAML_EDITOR",
		msg,
		ErrInvalidConfig,
	)
}

// DecompileYAMLToComposerJSON is intentionally deferred in v0.1; Composer only compiles JSON -> YAML.
func DecompileYAMLToComposerJSON(_ string) (string, error) {
	return "", ErrTwoWayYAMLToJSONSync()
}

func cloneComposerComponents(items []ComposerComponent) []ComposerComponent {
	if items == nil {
		return nil
	}
	out := make([]ComposerComponent, len(items))
	for i, item := range items {
		out[i] = item.Clone()
	}
	return out
}

func cloneComposerPipelines(items []ComposerPipeline) []ComposerPipeline {
	if items == nil {
		return nil
	}
	out := make([]ComposerPipeline, len(items))
	for i, item := range items {
		out[i] = item.Clone()
	}
	return out
}

func deepCloneMap(src map[string]any) map[string]any {
	if src == nil {
		return nil
	}
	dst := maps.Clone(src)
	for k, v := range dst {
		dst[k] = deepCloneValue(v)
	}
	return dst
}

func deepCloneValue(v any) any {
	switch typed := v.(type) {
	case map[string]any:
		return deepCloneMap(typed)
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = deepCloneValue(item)
		}
		return out
	default:
		return typed
	}
}
