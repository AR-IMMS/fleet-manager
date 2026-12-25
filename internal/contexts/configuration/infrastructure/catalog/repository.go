package catalog

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
)

//go:embed assets/catalog.v0.1.0.json
var embeddedCatalogV010JSON []byte

//go:embed assets/templates.v0.1.0.json
var embeddedTemplatesV010JSON []byte

//go:embed assets/catalog.v0.2.0.json
var embeddedCatalogV020JSON []byte

//go:embed assets/templates.v0.2.0.json
var embeddedTemplatesV020JSON []byte

//go:embed assets/catalog.v0.3.0.json
var embeddedCatalogV030JSON []byte

//go:embed assets/templates.v0.3.0.json
var embeddedTemplatesV030JSON []byte

type rawCatalogFile struct {
	CatalogVersion string            `json:"catalog_version"`
	Components     []rawCatalogEntry `json:"components"`
}

type rawCatalogEntry struct {
	Kind              string          `json:"kind"`
	Type              string          `json:"type"`
	DisplayName       string          `json:"display_name"`
	Description       string          `json:"description"`
	SupportedSignals  []string        `json:"supported_signals"`
	Platforms         []string        `json:"platforms"`
	SupervisorManaged bool            `json:"supervisor_managed"`
	JSONSchema        json.RawMessage `json:"json_schema"`
}

type rawTemplatesFile struct {
	Templates []rawTemplateEntry `json:"templates"`
}

type rawTemplateEntry struct {
	TemplateID         string                `json:"template_id"`
	Name               string                `json:"name"`
	Description        string                `json:"description"`
	Stack              string                `json:"stack"`
	Signal             string                `json:"signal"`
	Platforms          []string              `json:"platforms"`
	Defaults           map[string]string     `json:"defaults"`
	ParamsSchema       json.RawMessage       `json:"params_schema"`
	RequiredComponents []domain.ComponentRef `json:"required_components"`
	Draft              json.RawMessage       `json:"draft"`
}

type catalogItem struct {
	component domain.CatalogComponent
	schema    *jsonSchemaNode
}

type templateItem struct {
	template     domain.IntegrationTemplate
	defaults     map[string]string
	paramsSchema *jsonSchemaNode
	draftRaw     any
}

// EmbeddedRepository serves curated Collector components and Copy-on-Create starter templates
// from versioned JSON assets compiled into the binary.
type EmbeddedRepository struct {
	version      string
	components   []domain.CatalogComponent
	componentIdx map[domain.ComponentRef]catalogItem
	templates    []domain.IntegrationTemplate
	templateByID map[string]templateItem
}

// NewEmbeddedRepository parses, validates, and indexes the default v0.3.0 embedded catalog and template assets.
func NewEmbeddedRepository() (*EmbeddedRepository, error) {
	return NewEmbeddedRepositoryForVersion("v0.3.0")
}

// NewEmbeddedRepositoryForVersion loads a specific embedded catalog version ("v0.1.0", "v0.2.0", or "v0.3.0").
func NewEmbeddedRepositoryForVersion(version string) (*EmbeddedRepository, error) {
	switch strings.TrimSpace(version) {
	case "v0.1.0":
		return newEmbeddedRepositoryFromAssets(embeddedCatalogV010JSON, embeddedTemplatesV010JSON)
	case "v0.2.0":
		return newEmbeddedRepositoryFromAssets(embeddedCatalogV020JSON, embeddedTemplatesV020JSON)
	case "v0.3.0":
		return newEmbeddedRepositoryFromAssets(embeddedCatalogV030JSON, embeddedTemplatesV030JSON)
	default:
		return nil, fmt.Errorf("unsupported embedded catalog version %q", version)
	}
}

func newEmbeddedRepositoryFromAssets(catalogJSON, templatesJSON []byte) (*EmbeddedRepository, error) {
	var catFile rawCatalogFile
	if err := json.Unmarshal(catalogJSON, &catFile); err != nil {
		return nil, fmt.Errorf("decode embedded catalog: %w", err)
	}
	if strings.TrimSpace(catFile.CatalogVersion) == "" {
		return nil, fmt.Errorf("embedded catalog_version is required")
	}

	components := make([]domain.CatalogComponent, 0, len(catFile.Components))
	compIdx := make(map[domain.ComponentRef]catalogItem, len(catFile.Components))
	for _, entry := range catFile.Components {
		if !domain.ValidateComponentKind(entry.Kind) || strings.TrimSpace(entry.Type) == "" {
			return nil, fmt.Errorf("invalid embedded catalog entry %s/%s", entry.Kind, entry.Type)
		}
		compactSchema, err := compactJSONBytes(entry.JSONSchema)
		if err != nil {
			return nil, fmt.Errorf("compact schema for %s/%s: %w", entry.Kind, entry.Type, err)
		}
		parsedSchema, err := parseJSONSchema(compactSchema)
		if err != nil {
			return nil, fmt.Errorf("parse schema for %s/%s: %w", entry.Kind, entry.Type, err)
		}
		platforms, err := normalizePlatforms(entry.Platforms)
		if err != nil {
			return nil, fmt.Errorf("invalid platforms for component %s/%s: %w", entry.Kind, entry.Type, err)
		}
		comp := domain.CatalogComponent{
			Kind:              entry.Kind,
			Type:              entry.Type,
			DisplayName:       entry.DisplayName,
			Description:       entry.Description,
			SupportedSignals:  slices.Clone(entry.SupportedSignals),
			JSONSchema:        compactSchema,
			SupervisorManaged: entry.SupervisorManaged,
			Platforms:         platforms,
		}
		ref := domain.ComponentRef{Kind: comp.Kind, Type: comp.Type}
		if _, dup := compIdx[ref]; dup {
			return nil, fmt.Errorf("duplicate embedded catalog component %s/%s", comp.Kind, comp.Type)
		}
		components = append(components, comp)
		compIdx[ref] = catalogItem{component: comp, schema: parsedSchema}
	}
	slices.SortFunc(components, func(a, b domain.CatalogComponent) int {
		if c := strings.Compare(a.Kind, b.Kind); c != 0 {
			return c
		}
		return strings.Compare(a.Type, b.Type)
	})

	var tmplFile rawTemplatesFile
	if err := json.Unmarshal(templatesJSON, &tmplFile); err != nil {
		return nil, fmt.Errorf("decode embedded templates: %w", err)
	}

	templates := make([]domain.IntegrationTemplate, 0, len(tmplFile.Templates))
	tmplByID := make(map[string]templateItem, len(tmplFile.Templates))
	for _, entry := range tmplFile.Templates {
		if strings.TrimSpace(entry.TemplateID) == "" {
			return nil, fmt.Errorf("embedded template_id is required")
		}
		for _, reqComp := range entry.RequiredComponents {
			if _, ok := compIdx[reqComp]; !ok {
				return nil, fmt.Errorf("template %q references non-catalog component %s/%s", entry.TemplateID, reqComp.Kind, reqComp.Type)
			}
		}
		compactParamsSchema, err := compactJSONBytes(entry.ParamsSchema)
		if err != nil {
			return nil, fmt.Errorf("compact params schema for %q: %w", entry.TemplateID, err)
		}
		parsedParamsSchema, err := parseJSONSchema(compactParamsSchema)
		if err != nil {
			return nil, fmt.Errorf("parse params schema for %q: %w", entry.TemplateID, err)
		}
		compactDraft, err := compactJSONBytes(entry.Draft)
		if err != nil {
			return nil, fmt.Errorf("compact draft for %q: %w", entry.TemplateID, err)
		}
		var draftAny any
		if err := json.Unmarshal([]byte(compactDraft), &draftAny); err != nil {
			return nil, fmt.Errorf("decode draft for %q: %w", entry.TemplateID, err)
		}
		var draftDoc domain.ComposerDocument
		if err := json.Unmarshal([]byte(compactDraft), &draftDoc); err != nil {
			return nil, fmt.Errorf("decode composer draft for %q: %w", entry.TemplateID, err)
		}
		stack := strings.TrimSpace(entry.Stack)
		signal := strings.TrimSpace(entry.Signal)
		if stack != "" {
			if !domain.ValidateStack(stack) {
				return nil, fmt.Errorf("template %q has unsupported stack %q", entry.TemplateID, stack)
			}
			if signal == "" {
				return nil, fmt.Errorf("template %q with stack %q requires signal", entry.TemplateID, stack)
			}
		}
		if signal != "" {
			if !domain.ValidateSignal(signal) {
				return nil, fmt.Errorf("template %q has unsupported signal %q", entry.TemplateID, signal)
			}
			if len(draftDoc.Pipelines) == 0 {
				return nil, fmt.Errorf("template %q with signal %q must declare at least one pipeline", entry.TemplateID, signal)
			}
			for _, p := range draftDoc.Pipelines {
				if strings.TrimSpace(p.Signal) != signal {
					return nil, fmt.Errorf("template %q declares signal %q but pipeline %q has signal %q", entry.TemplateID, signal, p.ID(), p.Signal)
				}
			}
		}
		tmplPlatforms, err := normalizePlatforms(entry.Platforms)
		if err != nil {
			return nil, fmt.Errorf("invalid platforms for template %q: %w", entry.TemplateID, err)
		}
		tmpl := domain.IntegrationTemplate{
			TemplateID:         entry.TemplateID,
			Name:               entry.Name,
			Description:        entry.Description,
			ParamsSchemaJSON:   compactParamsSchema,
			DraftTemplateJSON:  compactDraft,
			RequiredComponents: domain.CanonicalizeComponents(entry.RequiredComponents),
			Stack:              stack,
			Signal:             signal,
			Platforms:          tmplPlatforms,
		}
		if _, dup := tmplByID[tmpl.TemplateID]; dup {
			return nil, fmt.Errorf("duplicate embedded template_id %q", tmpl.TemplateID)
		}
		templates = append(templates, tmpl)
		tmplByID[tmpl.TemplateID] = templateItem{
			template:     tmpl,
			defaults:     maps.Clone(entry.Defaults),
			paramsSchema: parsedParamsSchema,
			draftRaw:     draftAny,
		}
	}
	slices.SortFunc(templates, func(a, b domain.IntegrationTemplate) int {
		return strings.Compare(a.TemplateID, b.TemplateID)
	})

	return &EmbeddedRepository{
		version:      catFile.CatalogVersion,
		components:   components,
		componentIdx: compIdx,
		templates:    templates,
		templateByID: tmplByID,
	}, nil
}

// Version returns the embedded catalog version tag.
func (r *EmbeddedRepository) Version() string {
	return r.version
}

// ListComponents returns defensive clones of catalog components filtered by optional kind.
func (r *EmbeddedRepository) ListComponents(_ context.Context, kind string) ([]domain.CatalogComponent, error) {
	out := make([]domain.CatalogComponent, 0, len(r.components))
	for _, comp := range r.components {
		if kind != "" && comp.Kind != kind {
			continue
		}
		out = append(out, comp.Clone())
	}
	return out, nil
}

// LookupComponent looks up a component in the embedded catalog.
func (r *EmbeddedRepository) LookupComponent(_ context.Context, kind, typ string) (domain.CatalogComponent, bool) {
	item, ok := r.componentIdx[domain.ComponentRef{Kind: kind, Type: typ}]
	if !ok {
		return domain.CatalogComponent{}, false
	}
	return item.component.Clone(), true
}

func (r *EmbeddedRepository) lookupSchema(kind, typ string) (*jsonSchemaNode, bool) {
	item, ok := r.componentIdx[domain.ComponentRef{Kind: kind, Type: typ}]
	if !ok {
		return nil, false
	}
	return item.schema, true
}

// ListTemplates returns cursor-paginated Copy-on-Create starter templates sorted by template_id.
func (r *EmbeddedRepository) ListTemplates(_ context.Context, query port.TemplateListQuery) (port.TemplatePage, error) {
	limit := query.Limit
	if limit <= 0 {
		limit = domain.DefaultListLimit
	} else if limit > domain.MaxListLimit {
		limit = domain.MaxListLimit
	}

	startIdx := 0
	if query.Cursor != "" {
		found := false
		for i, tmpl := range r.templates {
			if tmpl.TemplateID > query.Cursor {
				startIdx = i
				found = true
				break
			}
		}
		if !found {
			return port.TemplatePage{Items: []domain.IntegrationTemplate{}}, nil
		}
	}

	endIdx := startIdx + limit
	var nextCursor string
	if endIdx < len(r.templates) {
		nextCursor = r.templates[endIdx-1].TemplateID
	} else {
		endIdx = len(r.templates)
	}

	items := make([]domain.IntegrationTemplate, 0, endIdx-startIdx)
	for _, tmpl := range r.templates[startIdx:endIdx] {
		items = append(items, tmpl.Clone())
	}
	return port.TemplatePage{
		Items:      items,
		NextCursor: nextCursor,
	}, nil
}

// GetTemplate returns a defensive clone of a starter template by ID.
func (r *EmbeddedRepository) GetTemplate(_ context.Context, templateID string) (domain.IntegrationTemplate, error) {
	item, ok := r.templateByID[strings.TrimSpace(templateID)]
	if !ok {
		return domain.IntegrationTemplate{}, domain.ErrTemplateNotFound
	}
	return item.template.Clone(), nil
}

// Instantiate merges optional parameters with template defaults, validates them,
// and materializes an independent Copy-on-Create Composer JSON snapshot.
func (r *EmbeddedRepository) Instantiate(_ context.Context, templateID string, paramsJSON string) (port.InstantiatedDraft, error) {
	item, ok := r.templateByID[strings.TrimSpace(templateID)]
	if !ok {
		return port.InstantiatedDraft{}, domain.ErrTemplateNotFound
	}

	merged := make(map[string]any, len(item.defaults))
	for k, v := range item.defaults {
		merged[k] = v
	}
	if strings.TrimSpace(paramsJSON) != "" {
		userParams, err := decodeStrictJSONObject(paramsJSON, "params_json")
		if err != nil {
			return port.InstantiatedDraft{}, err
		}
		for k, v := range userParams {
			merged[k] = v
		}
	}

	if err := validateAgainstSchema(item.paramsSchema, merged, "params", false); err != nil {
		return port.InstantiatedDraft{}, fmt.Errorf("%w: %v", domain.ErrInvalidRequest, err)
	}

	substValues := make(map[string]string, len(merged))
	for k, v := range merged {
		strVal, ok := v.(string)
		if !ok {
			return port.InstantiatedDraft{}, fmt.Errorf("%w: template parameter %q must be a string", domain.ErrInvalidRequest, k)
		}
		substValues[k] = strVal
	}

	clonedDraft := substitutePlaceholders(item.draftRaw, substValues)
	encoded, err := json.Marshal(clonedDraft)
	if err != nil {
		return port.InstantiatedDraft{}, fmt.Errorf("encode instantiated draft: %w", err)
	}
	return port.InstantiatedDraft{
		DraftJSON:          string(encoded),
		RequiredComponents: slices.Clone(item.template.RequiredComponents),
	}, nil
}

func substitutePlaceholders(node any, params map[string]string) any {
	switch typed := node.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for k, v := range typed {
			out[k] = substitutePlaceholders(v, params)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = substitutePlaceholders(item, params)
		}
		return out
	case string:
		res := typed
		for k, v := range params {
			res = strings.ReplaceAll(res, "{{"+k+"}}", v)
		}
		return res
	default:
		return typed
	}
}

func compactJSONBytes(raw json.RawMessage) (string, error) {
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func normalizePlatforms(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		p := strings.TrimSpace(item)
		if !domain.ValidatePlatform(p) {
			return nil, fmt.Errorf("unsupported platform %q", item)
		}
		if _, dup := seen[p]; dup {
			return nil, fmt.Errorf("duplicate platform %q", p)
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	return out, nil
}

func decodeStrictJSONObject(raw, label string) (map[string]any, error) {
	dec := json.NewDecoder(strings.NewReader(raw))
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil {
		return nil, fmt.Errorf("%w: invalid %s JSON: %v", domain.ErrInvalidRequest, label, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("%w: %s must contain a single JSON object", domain.ErrInvalidRequest, label)
	}
	if obj == nil {
		return nil, fmt.Errorf("%w: %s must be a JSON object", domain.ErrInvalidRequest, label)
	}
	return obj, nil
}
