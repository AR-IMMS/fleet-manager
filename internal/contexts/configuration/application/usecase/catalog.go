package usecase

import (
	"context"
	"fmt"
	"strings"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
)

// ListCatalogComponentsUseCase exposes curated ar-imms-otelcol components and schemas.
type ListCatalogComponentsUseCase struct {
	Catalog port.CatalogRepository
}

// Execute returns curated components optionally filtered by canonical kind.
func (uc ListCatalogComponentsUseCase) Execute(ctx context.Context, kind string) (string, []domain.CatalogComponent, error) {
	if ctx == nil {
		return "", nil, fmt.Errorf("%w: context is required", domain.ErrInvalidRequest)
	}
	if uc.Catalog == nil {
		return "", nil, fmt.Errorf("%w: component catalog is unavailable", domain.ErrStoreUnavailable)
	}
	normalizedKind := strings.TrimSpace(kind)
	if normalizedKind != "" && !domain.ValidateComponentKind(normalizedKind) {
		return "", nil, fmt.Errorf("%w: unsupported component kind %q", domain.ErrInvalidRequest, normalizedKind)
	}
	items, err := uc.Catalog.ListComponents(ctx, normalizedKind)
	if err != nil {
		return "", nil, err
	}
	return uc.Catalog.Version(), items, nil
}

// InstantiateTemplateRequest captures input for Copy-on-Create template instantiation.
type InstantiateTemplateRequest struct {
	TemplateID  string
	ParamsJSON  string
	InheritLive bool
}

// InstantiateTemplateResult returns an independent Composer JSON draft and compiled YAML preview.
type InstantiateTemplateResult struct {
	DraftJSON          string
	RawYAMLPreview     string
	RequiredComponents []domain.ComponentRef
	ReferencedEnvVars  []string
}

// InstantiateBundleRequest captures multi-template selection for deterministic bundling.
type InstantiateBundleRequest struct {
	Items       []port.TemplateBundleItem
	InheritLive bool
}

// TemplateUseCase lists starter templates and creates independent Copy-on-Create Composer drafts.
type TemplateUseCase struct {
	Templates port.TemplateRepository
	Compiler  port.ComposerCompiler
	Guard     port.SecretGuard
	PathGuard port.PathGuard
	Extractor port.ComponentExtractor
}

// List returns cursor-paginated starter integration templates.
func (uc TemplateUseCase) List(ctx context.Context, query port.TemplateListQuery) (port.TemplatePage, error) {
	if ctx == nil {
		return port.TemplatePage{}, fmt.Errorf("%w: context is required", domain.ErrInvalidRequest)
	}
	if uc.Templates == nil {
		return port.TemplatePage{}, fmt.Errorf("%w: template repository is unavailable", domain.ErrStoreUnavailable)
	}
	if query.Limit <= 0 {
		query.Limit = domain.DefaultListLimit
	} else if query.Limit > domain.MaxListLimit {
		query.Limit = domain.MaxListLimit
	}
	query.Cursor = strings.TrimSpace(query.Cursor)
	return uc.Templates.ListTemplates(ctx, query)
}

// Instantiate creates an independent Copy-on-Create Composer draft, compiles its YAML preview,
// and enforces Secret Guard checks before returning.
func (uc TemplateUseCase) Instantiate(ctx context.Context, req InstantiateTemplateRequest) (InstantiateTemplateResult, error) {
	if ctx == nil {
		return InstantiateTemplateResult{}, fmt.Errorf("%w: context is required", domain.ErrInvalidRequest)
	}
	if req.InheritLive {
		return InstantiateTemplateResult{}, domain.ErrLiveTemplateInheritance()
	}
	if uc.Templates == nil || uc.Compiler == nil || uc.Guard == nil || uc.Extractor == nil {
		return InstantiateTemplateResult{}, fmt.Errorf("%w: template dependencies are incomplete", domain.ErrStoreUnavailable)
	}
	templateID := strings.TrimSpace(req.TemplateID)
	if templateID == "" {
		return InstantiateTemplateResult{}, fmt.Errorf("%w: template_id is required", domain.ErrInvalidRequest)
	}
	draft, err := uc.Templates.Instantiate(ctx, templateID, req.ParamsJSON)
	if err != nil {
		return InstantiateTemplateResult{}, err
	}
	compiledYAML, err := uc.Compiler.Compile(ctx, draft.DraftJSON)
	if err != nil {
		return InstantiateTemplateResult{}, err
	}
	normalizedYAML, envVars, components, err := runInspectionPipeline(uc.Guard, uc.PathGuard, uc.Extractor, compiledYAML)
	if err != nil {
		return InstantiateTemplateResult{}, err
	}
	if len(components) == 0 {
		components = domain.CanonicalizeComponents(draft.RequiredComponents)
	}
	return InstantiateTemplateResult{
		DraftJSON:          draft.DraftJSON,
		RawYAMLPreview:     normalizedYAML,
		RequiredComponents: components,
		ReferencedEnvVars:  domain.FilterUserEnvVars(envVars),
	}, nil
}

// InstantiateBundle instantiates multiple starter templates, merges them deterministically,
// compiles the combined YAML preview, and enforces Secret Guard and Path Guard checks.
func (uc TemplateUseCase) InstantiateBundle(ctx context.Context, req InstantiateBundleRequest) (InstantiateTemplateResult, error) {
	if ctx == nil {
		return InstantiateTemplateResult{}, fmt.Errorf("%w: context is required", domain.ErrInvalidRequest)
	}
	if req.InheritLive {
		return InstantiateTemplateResult{}, domain.ErrLiveTemplateInheritance()
	}
	if uc.Templates == nil || uc.Compiler == nil || uc.Guard == nil || uc.Extractor == nil {
		return InstantiateTemplateResult{}, fmt.Errorf("%w: template dependencies are incomplete", domain.ErrStoreUnavailable)
	}
	draft, err := uc.Templates.InstantiateBundle(ctx, req.Items)
	if err != nil {
		return InstantiateTemplateResult{}, err
	}
	compiledYAML, err := uc.Compiler.Compile(ctx, draft.DraftJSON)
	if err != nil {
		return InstantiateTemplateResult{}, err
	}
	normalizedYAML, envVars, components, err := runInspectionPipeline(uc.Guard, uc.PathGuard, uc.Extractor, compiledYAML)
	if err != nil {
		return InstantiateTemplateResult{}, err
	}
	if len(components) == 0 {
		components = domain.CanonicalizeComponents(draft.RequiredComponents)
	}
	return InstantiateTemplateResult{
		DraftJSON:          draft.DraftJSON,
		RawYAMLPreview:     normalizedYAML,
		RequiredComponents: components,
		ReferencedEnvVars:  domain.FilterUserEnvVars(envVars),
	}, nil
}
