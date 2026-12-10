package catalog

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
	"gopkg.in/yaml.v3"
)

var (
	componentTypePattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	componentNamePattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

// Compiler compiles Composer JSON v1 deterministically into LF-normalized OTel Collector YAML.
type Compiler struct {
	catalog       port.CatalogRepository
	schemaLookup  func(kind, typ string) (*jsonSchemaNode, bool)
	parsedSchemas map[domain.ComponentRef]*jsonSchemaNode
}

// NewCompiler constructs a 1-way ComposerCompiler backed by the curated CatalogRepository.
func NewCompiler(catalog port.CatalogRepository) (*Compiler, error) {
	if catalog == nil {
		return nil, fmt.Errorf("catalog repository is required")
	}
	c := &Compiler{
		catalog:       catalog,
		parsedSchemas: make(map[domain.ComponentRef]*jsonSchemaNode),
	}
	if repo, ok := catalog.(*EmbeddedRepository); ok {
		c.schemaLookup = repo.lookupSchema
	}
	return c, nil
}

// Compile validates composerJSON against the curated catalog and schemas, enforces pipeline
// integrity, and renders a deterministic, key-sorted, LF-normalized OTel Collector YAML document.
func (c *Compiler) Compile(_ context.Context, composerJSON string) (string, error) {
	if c == nil || c.catalog == nil {
		return "", fmt.Errorf("%w: composer compiler is not initialized", domain.ErrStoreUnavailable)
	}
	if strings.TrimSpace(composerJSON) == "" {
		return "", fmt.Errorf("%w: composer_json is required", domain.ErrInvalidRequest)
	}

	topKeys, err := decodeRawTopObject(composerJSON)
	if err != nil {
		return "", err
	}
	if err := checkAllowedTopLevelKeys(topKeys); err != nil {
		return "", err
	}

	var doc domain.ComposerDocument
	dec := json.NewDecoder(strings.NewReader(composerJSON))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		if strings.Contains(err.Error(), "unknown field") {
			return "", domain.ErrFallbackToRawYAML(err.Error())
		}
		return "", fmt.Errorf("%w: invalid composer_json: %v", domain.ErrInvalidRequest, err)
	}

	schemaVer := strings.TrimSpace(doc.SchemaVersion)
	if schemaVer != "" && schemaVer != domain.ComposerSchemaVersionV1 {
		return "", domain.ErrFallbackToRawYAML(fmt.Sprintf("unsupported schema_version %q", schemaVer))
	}

	declared := map[string]map[string]componentEntry{
		domain.KindExtension: make(map[string]componentEntry, len(doc.Extensions)),
		domain.KindReceiver:  make(map[string]componentEntry, len(doc.Receivers)),
		domain.KindProcessor: make(map[string]componentEntry, len(doc.Processors)),
		domain.KindExporter:  make(map[string]componentEntry, len(doc.Exporters)),
	}

	if err := c.validateSection(domain.KindExtension, doc.Extensions, declared[domain.KindExtension]); err != nil {
		return "", err
	}
	if err := c.validateSection(domain.KindReceiver, doc.Receivers, declared[domain.KindReceiver]); err != nil {
		return "", err
	}
	if err := c.validateSection(domain.KindProcessor, doc.Processors, declared[domain.KindProcessor]); err != nil {
		return "", err
	}
	if err := c.validateSection(domain.KindExporter, doc.Exporters, declared[domain.KindExporter]); err != nil {
		return "", err
	}

	pipelines, err := validatePipelines(doc.Pipelines, declared)
	if err != nil {
		return "", err
	}

	return renderDeterministicYAML(declared, pipelines)
}

type componentEntry struct {
	spec domain.CatalogComponent
	comp domain.ComposerComponent
	id   string
}

func (c *Compiler) validateSection(kind string, items []domain.ComposerComponent, out map[string]componentEntry) error {
	for i, item := range items {
		typ := strings.TrimSpace(item.Type)
		if !componentTypePattern.MatchString(typ) {
			return fmt.Errorf("%w: invalid %s component type %q at index %d", domain.ErrInvalidRequest, kind, item.Type, i)
		}
		name := strings.TrimSpace(item.Name)
		if name != "" && !componentNamePattern.MatchString(name) {
			return fmt.Errorf("%w: invalid %s component name %q at %s", domain.ErrInvalidRequest, kind, item.Name, typ)
		}
		item.Type = typ
		item.Name = name
		id := item.ID()
		if _, dup := out[id]; dup {
			return fmt.Errorf("%w: duplicate %s component %q", domain.ErrInvalidConfig, kind, id)
		}

		spec, ok := c.catalog.LookupComponent(context.Background(), kind, typ)
		if !ok {
			return domain.ErrArbitraryContribComponent(kind, typ)
		}
		if spec.SupervisorManaged {
			return domain.ErrFallbackToRawYAML(fmt.Sprintf("%s %q is managed exclusively by OpAMP Supervisor", kind, typ))
		}

		cfg := item.Config
		if cfg == nil {
			cfg = map[string]any{}
		}
		schema, err := c.getParsedSchema(spec)
		if err != nil {
			return fmt.Errorf("%w: %v", domain.ErrStoreUnavailable, err)
		}
		if err := validateAgainstSchema(schema, cfg, kind+"."+id, true); err != nil {
			return err
		}
		out[id] = componentEntry{spec: spec, comp: item, id: id}
	}
	return nil
}

func (c *Compiler) getParsedSchema(spec domain.CatalogComponent) (*jsonSchemaNode, error) {
	if c.schemaLookup != nil {
		if schema, ok := c.schemaLookup(spec.Kind, spec.Type); ok {
			return schema, nil
		}
	}
	ref := domain.ComponentRef{Kind: spec.Kind, Type: spec.Type}
	if cached, ok := c.parsedSchemas[ref]; ok {
		return cached, nil
	}
	parsed, err := parseJSONSchema(spec.JSONSchema)
	if err != nil {
		return nil, err
	}
	c.parsedSchemas[ref] = parsed
	return parsed, nil
}

func validatePipelines(items []domain.ComposerPipeline, declared map[string]map[string]componentEntry) (map[string]domain.ComposerPipeline, error) {
	if len(items) == 0 {
		return nil, fmt.Errorf("%w: at least one pipeline is required", domain.ErrInvalidConfig)
	}
	out := make(map[string]domain.ComposerPipeline, len(items))
	for i, p := range items {
		p.Signal = strings.TrimSpace(p.Signal)
		p.Name = strings.TrimSpace(p.Name)
		if !domain.ValidateSignal(p.Signal) {
			return nil, fmt.Errorf("%w: invalid pipeline signal %q at index %d", domain.ErrInvalidConfig, p.Signal, i)
		}
		if p.Name != "" && !componentNamePattern.MatchString(p.Name) {
			return nil, fmt.Errorf("%w: invalid pipeline name %q", domain.ErrInvalidRequest, p.Name)
		}
		pid := p.ID()
		if _, dup := out[pid]; dup {
			return nil, fmt.Errorf("%w: duplicate pipeline %q", domain.ErrInvalidConfig, pid)
		}
		if len(p.Receivers) == 0 {
			return nil, fmt.Errorf("%w: pipeline %q requires at least one receiver", domain.ErrInvalidConfig, pid)
		}
		if len(p.Exporters) == 0 {
			return nil, fmt.Errorf("%w: pipeline %q requires at least one exporter", domain.ErrInvalidConfig, pid)
		}
		if err := checkPipelineRefs(pid, p.Signal, domain.KindReceiver, p.Receivers, declared[domain.KindReceiver]); err != nil {
			return nil, err
		}
		if err := checkPipelineRefs(pid, p.Signal, domain.KindProcessor, p.Processors, declared[domain.KindProcessor]); err != nil {
			return nil, err
		}
		if err := checkPipelineRefs(pid, p.Signal, domain.KindExporter, p.Exporters, declared[domain.KindExporter]); err != nil {
			return nil, err
		}
		out[pid] = p
	}
	return out, nil
}

func checkPipelineRefs(pipelineID, signal, kind string, ids []string, section map[string]componentEntry) error {
	for _, rawID := range ids {
		id := strings.TrimSpace(rawID)
		entry, ok := section[id]
		if !ok {
			return fmt.Errorf("%w: pipeline %q references undeclared %s %q", domain.ErrInvalidConfig, pipelineID, kind, rawID)
		}
		if !slices.Contains(entry.spec.SupportedSignals, signal) {
			return fmt.Errorf("%w: %s %q does not support pipeline signal %q", domain.ErrInvalidConfig, kind, id, signal)
		}
	}
	return nil
}

func renderDeterministicYAML(declared map[string]map[string]componentEntry, pipelines map[string]domain.ComposerPipeline) (string, error) {
	root := &yaml.Node{Kind: yaml.MappingNode}

	appendComponentSectionYAML(root, "extensions", declared[domain.KindExtension])
	appendComponentSectionYAML(root, "receivers", declared[domain.KindReceiver])
	appendComponentSectionYAML(root, "processors", declared[domain.KindProcessor])
	appendComponentSectionYAML(root, "exporters", declared[domain.KindExporter])

	serviceMap := &yaml.Node{Kind: yaml.MappingNode}
	if extSection := declared[domain.KindExtension]; len(extSection) > 0 {
		extIDs := sortedMapKeys(extSection)
		appendMappingPair(serviceMap, "extensions", buildStringSeqNode(extIDs))
	}

	pipelinesMap := &yaml.Node{Kind: yaml.MappingNode}
	for _, pid := range sortedMapKeys(pipelines) {
		p := pipelines[pid]
		pMap := &yaml.Node{Kind: yaml.MappingNode}
		appendMappingPair(pMap, "receivers", buildStringSeqNode(trimAll(p.Receivers)))
		if len(p.Processors) > 0 {
			// Preserve exact processor execution order declared by the user/template.
			appendMappingPair(pMap, "processors", buildStringSeqNode(trimAll(p.Processors)))
		}
		appendMappingPair(pMap, "exporters", buildStringSeqNode(trimAll(p.Exporters)))
		appendMappingPair(pipelinesMap, pid, pMap)
	}
	appendMappingPair(serviceMap, "pipelines", pipelinesMap)
	appendMappingPair(root, "service", serviceMap)

	doc := &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{root}}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return "", fmt.Errorf("encode deterministic YAML: %w", err)
	}
	if err := enc.Close(); err != nil {
		return "", fmt.Errorf("close YAML encoder: %w", err)
	}
	return domain.NormalizeYAML(buf.String()), nil
}

func appendComponentSectionYAML(root *yaml.Node, sectionName string, entries map[string]componentEntry) {
	if len(entries) == 0 {
		return
	}
	secMap := &yaml.Node{Kind: yaml.MappingNode}
	for _, id := range sortedMapKeys(entries) {
		appendMappingPair(secMap, id, toYAMLNode(entries[id].comp.Config))
	}
	appendMappingPair(root, sectionName, secMap)
}

func toYAMLNode(val any) *yaml.Node {
	switch typed := val.(type) {
	case nil:
		return &yaml.Node{Kind: yaml.MappingNode}
	case map[string]any:
		m := &yaml.Node{Kind: yaml.MappingNode}
		for _, k := range sortedMapKeys(typed) {
			appendMappingPair(m, k, toYAMLNode(typed[k]))
		}
		return m
	case []any:
		seq := &yaml.Node{Kind: yaml.SequenceNode}
		for _, item := range typed {
			seq.Content = append(seq.Content, toYAMLNode(item))
		}
		return seq
	case string:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: typed}
	case bool:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: strconv.FormatBool(typed)}
	case float64:
		if float64(int64(typed)) == typed {
			return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.FormatInt(int64(typed), 10)}
		}
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!float", Value: strconv.FormatFloat(typed, 'g', -1, 64)}
	case int:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(typed)}
	default:
		return &yaml.Node{Kind: yaml.ScalarNode, Value: fmt.Sprint(typed)}
	}
}

func appendMappingPair(mapping *yaml.Node, key string, value *yaml.Node) {
	mapping.Content = append(mapping.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
		value,
	)
}

func buildStringSeqNode(items []string) *yaml.Node {
	seq := &yaml.Node{Kind: yaml.SequenceNode}
	for _, item := range items {
		seq.Content = append(seq.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: item})
	}
	return seq
}

func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func trimAll(items []string) []string {
	out := make([]string, len(items))
	for i, s := range items {
		out[i] = strings.TrimSpace(s)
	}
	return out
}

func decodeRawTopObject(raw string) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(strings.NewReader(raw))
	var top map[string]json.RawMessage
	if err := dec.Decode(&top); err != nil {
		return nil, fmt.Errorf("%w: invalid composer_json: %v", domain.ErrInvalidRequest, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("%w: composer_json must contain a single JSON object", domain.ErrInvalidRequest)
	}
	if top == nil {
		return nil, fmt.Errorf("%w: composer_json must be a JSON object", domain.ErrInvalidRequest)
	}
	return top, nil
}

func checkAllowedTopLevelKeys(top map[string]json.RawMessage) error {
	keys := sortedMapKeys(top)
	for _, k := range keys {
		switch k {
		case "schema_version", "extensions", "receivers", "processors", "exporters", "pipelines":
		default:
			return domain.ErrFallbackToRawYAML(fmt.Sprintf("unsupported top-level key %q", k))
		}
	}
	return nil
}
