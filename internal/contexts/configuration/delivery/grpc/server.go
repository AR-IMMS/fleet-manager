// Package grpc exposes ConfigurationService over the private mTLS gRPC server.
package grpc

import (
	"context"
	"errors"
	"fmt"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
	fleetconfigv1 "github.com/AR-IMMS/fleet-manager/internal/gen/fleet/config/v1"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Dependencies holds the Configuration application use cases required by gRPC.
type Dependencies struct {
	Create    usecase.CreateRevisionUseCase
	Validate  usecase.ValidateConfigUseCase
	Queries   usecase.QueryRevisionUseCase
	Catalog   usecase.ListCatalogComponentsUseCase
	Templates usecase.TemplateUseCase
	Compose   usecase.ComposeRevisionUseCase
	Configs   usecase.ConfigurationUseCase
}

// Handler implements fleetconfigv1.ConfigurationServiceServer.
type Handler struct {
	fleetconfigv1.UnimplementedConfigurationServiceServer
	create    usecase.CreateRevisionUseCase
	validate  usecase.ValidateConfigUseCase
	queries   usecase.QueryRevisionUseCase
	catalog   usecase.ListCatalogComponentsUseCase
	templates usecase.TemplateUseCase
	compose   usecase.ComposeRevisionUseCase
	configs   usecase.ConfigurationUseCase
}

// NewHandler verifies required use-case dependencies before registration.
func NewHandler(deps Dependencies) (*Handler, error) {
	if deps.Create.Store == nil || deps.Create.Guard == nil || deps.Create.Extractor == nil || deps.Create.Validator == nil {
		return nil, fmt.Errorf("configuration CreateRevision dependencies are required")
	}
	if deps.Validate.Guard == nil || deps.Validate.Extractor == nil || deps.Validate.Validator == nil {
		return nil, fmt.Errorf("configuration ValidateConfig dependencies are required")
	}
	if deps.Queries.Store == nil {
		return nil, fmt.Errorf("configuration QueryRevision store is required")
	}
	if deps.Catalog.Catalog == nil {
		return nil, fmt.Errorf("configuration Catalog use case repository is required")
	}
	if deps.Templates.Templates == nil || deps.Templates.Compiler == nil || deps.Templates.Guard == nil || deps.Templates.Extractor == nil {
		return nil, fmt.Errorf("configuration Templates dependencies are required")
	}
	if deps.Compose.Compiler == nil || deps.Compose.Guard == nil || deps.Compose.Extractor == nil || deps.Compose.Validator == nil || deps.Compose.Store == nil {
		return nil, fmt.Errorf("configuration ComposeRevision dependencies are required")
	}
	if deps.Configs.ConfigStore == nil || deps.Configs.RevStore == nil || deps.Configs.Catalog == nil || deps.Configs.Guard == nil || deps.Configs.Extractor == nil || deps.Configs.Validator == nil {
		return nil, fmt.Errorf("configuration Configs dependencies are required")
	}
	return &Handler{
		create:    deps.Create,
		validate:  deps.Validate,
		queries:   deps.Queries,
		catalog:   deps.Catalog,
		templates: deps.Templates,
		compose:   deps.Compose,
		configs:   deps.Configs,
	}, nil
}

// Register binds ConfigurationService onto registrar.
func (h *Handler) Register(registrar grpc.ServiceRegistrar) {
	fleetconfigv1.RegisterConfigurationServiceServer(registrar, h)
}

// CreateRevision enforces actor metadata and runs offline validation before persisting.
func (h *Handler) CreateRevision(ctx context.Context, req *fleetconfigv1.CreateRevisionRequest) (*fleetconfigv1.CreateRevisionResponse, error) {
	actor, err := requireActorContext(ctx)
	if err != nil {
		return nil, err
	}
	if req == nil {
		return nil, mapError(fmt.Errorf("%w: request is required", domain.ErrInvalidRequest))
	}
	res, err := h.create.Execute(ctx, usecase.CreateRevisionRequest{
		RawYAML:     req.GetRawYaml(),
		Name:        req.GetName(),
		Description: req.GetDescription(),
		ActorID:     actor.ActorID,
	})
	if err != nil {
		return nil, mapError(err)
	}
	return &fleetconfigv1.CreateRevisionResponse{
		Revision:     toProtoRevision(res.Revision),
		Deduplicated: res.Deduplicated,
	}, nil
}

// GetRevision returns a single immutable revision by ID.
func (h *Handler) GetRevision(ctx context.Context, req *fleetconfigv1.GetRevisionRequest) (*fleetconfigv1.GetRevisionResponse, error) {
	if req == nil {
		return nil, mapError(fmt.Errorf("%w: request is required", domain.ErrInvalidRequest))
	}
	rev, err := h.queries.Get(ctx, req.GetRevisionId())
	if err != nil {
		return nil, mapError(err)
	}
	return &fleetconfigv1.GetRevisionResponse{
		Revision: toProtoRevision(rev),
	}, nil
}

// ListRevisions returns descending cursor-paginated revision summaries.
func (h *Handler) ListRevisions(ctx context.Context, req *fleetconfigv1.ListRevisionsRequest) (*fleetconfigv1.ListRevisionsResponse, error) {
	if req == nil {
		req = &fleetconfigv1.ListRevisionsRequest{}
	}
	source, err := fromProtoSource(req.GetSource())
	if err != nil {
		return nil, mapError(err)
	}
	page, err := h.queries.List(ctx, port.RevisionListQuery{
		Cursor: req.GetCursor(),
		Limit:  int(req.GetLimit()),
		Source: source,
	})
	if err != nil {
		return nil, mapError(err)
	}
	items := make([]*fleetconfigv1.RevisionSummary, 0, len(page.Items))
	for _, rev := range page.Items {
		items = append(items, toProtoRevisionSummary(rev))
	}
	return &fleetconfigv1.ListRevisionsResponse{
		Items:      items,
		NextCursor: page.NextCursor,
	}, nil
}

// ValidateConfig performs dry-run validation without persisting a revision.
func (h *Handler) ValidateConfig(ctx context.Context, req *fleetconfigv1.ValidateConfigRequest) (*fleetconfigv1.ValidateConfigResponse, error) {
	if req == nil {
		return nil, mapError(fmt.Errorf("%w: request is required", domain.ErrInvalidRequest))
	}
	report, err := h.validate.Execute(ctx, req.GetRawYaml())
	if err != nil {
		if errors.Is(err, domain.ErrInvalidConfig) && !errors.Is(err, domain.ErrUnsupportedConfmapScheme) {
			if !isSecretBranchError(err) {
				return &fleetconfigv1.ValidateConfigResponse{
					Valid:       false,
					Diagnostics: []string{err.Error()},
				}, nil
			}
		}
		return nil, mapError(err)
	}
	return &fleetconfigv1.ValidateConfigResponse{
		Valid:              report.Valid,
		RequiredComponents: toProtoComponents(report.RequiredComponents),
		ReferencedEnvVars:  append([]string(nil), report.ReferencedEnvVars...),
		Diagnostics:        report.Diagnostics,
	}, nil
}

// ListCatalogComponents returns curated ar-imms-otelcol components and their schemas.
func (h *Handler) ListCatalogComponents(ctx context.Context, req *fleetconfigv1.ListCatalogComponentsRequest) (*fleetconfigv1.ListCatalogComponentsResponse, error) {
	if req == nil {
		req = &fleetconfigv1.ListCatalogComponentsRequest{}
	}
	version, items, err := h.catalog.Execute(ctx, req.GetKind())
	if err != nil {
		return nil, mapError(err)
	}
	out := make([]*fleetconfigv1.CatalogComponent, 0, len(items))
	for _, item := range items {
		out = append(out, &fleetconfigv1.CatalogComponent{
			Kind:              item.Kind,
			Type:              item.Type,
			DisplayName:       item.DisplayName,
			Description:       item.Description,
			SupportedSignals:  append([]string(nil), item.SupportedSignals...),
			JsonSchema:        item.JSONSchema,
			SupervisorManaged: item.SupervisorManaged,
			Platforms:         append([]string(nil), item.Platforms...),
		})
	}
	return &fleetconfigv1.ListCatalogComponentsResponse{
		CatalogVersion: version,
		Items:          out,
	}, nil
}

// ListTemplates returns cursor-paginated Copy-on-Create starter integration templates.
func (h *Handler) ListTemplates(ctx context.Context, req *fleetconfigv1.ListTemplatesRequest) (*fleetconfigv1.ListTemplatesResponse, error) {
	if req == nil {
		req = &fleetconfigv1.ListTemplatesRequest{}
	}
	page, err := h.templates.List(ctx, port.TemplateListQuery{
		Cursor: req.GetCursor(),
		Limit:  int(req.GetLimit()),
	})
	if err != nil {
		return nil, mapError(err)
	}
	items := make([]*fleetconfigv1.IntegrationTemplateSummary, 0, len(page.Items))
	for _, tmpl := range page.Items {
		items = append(items, &fleetconfigv1.IntegrationTemplateSummary{
			TemplateId:         tmpl.TemplateID,
			Name:               tmpl.Name,
			Description:        tmpl.Description,
			ParamsSchemaJson:   tmpl.ParamsSchemaJSON,
			RequiredComponents: toProtoComponents(tmpl.RequiredComponents),
			Stack:              tmpl.Stack,
			Signal:             tmpl.Signal,
			Platforms:          append([]string(nil), tmpl.Platforms...),
		})
	}
	return &fleetconfigv1.ListTemplatesResponse{
		Items:      items,
		NextCursor: page.NextCursor,
	}, nil
}

// InstantiateTemplate materializes an independent Copy-on-Create Composer draft and YAML preview.
func (h *Handler) InstantiateTemplate(ctx context.Context, req *fleetconfigv1.InstantiateTemplateRequest) (*fleetconfigv1.InstantiateTemplateResponse, error) {
	if req == nil {
		return nil, mapError(fmt.Errorf("%w: request is required", domain.ErrInvalidRequest))
	}
	res, err := h.templates.Instantiate(ctx, usecase.InstantiateTemplateRequest{
		TemplateID:  req.GetTemplateId(),
		ParamsJSON:  req.GetParamsJson(),
		InheritLive: req.GetInheritLive(),
	})
	if err != nil {
		return nil, mapError(err)
	}
	return &fleetconfigv1.InstantiateTemplateResponse{
		DraftJson:          res.DraftJSON,
		RawYamlPreview:     res.RawYAMLPreview,
		RequiredComponents: toProtoComponents(res.RequiredComponents),
		ReferencedEnvVars:  append([]string(nil), res.ReferencedEnvVars...),
	}, nil
}

// InstantiateTemplateBundle materializes and merges multiple Copy-on-Create starter templates.
func (h *Handler) InstantiateTemplateBundle(ctx context.Context, req *fleetconfigv1.InstantiateTemplateBundleRequest) (*fleetconfigv1.InstantiateTemplateBundleResponse, error) {
	if req == nil {
		return nil, mapError(fmt.Errorf("%w: request is required", domain.ErrInvalidRequest))
	}
	items := make([]port.TemplateBundleItem, 0, len(req.GetItems()))
	for _, item := range req.GetItems() {
		items = append(items, port.TemplateBundleItem{
			TemplateID: item.GetTemplateId(),
			ParamsJSON: item.GetParamsJson(),
		})
	}
	res, err := h.templates.InstantiateBundle(ctx, usecase.InstantiateBundleRequest{
		Items:       items,
		InheritLive: req.GetInheritLive(),
	})
	if err != nil {
		return nil, mapError(err)
	}
	return &fleetconfigv1.InstantiateTemplateBundleResponse{
		DraftJson:          res.DraftJSON,
		RawYamlPreview:     res.RawYAMLPreview,
		RequiredComponents: toProtoComponents(res.RequiredComponents),
		ReferencedEnvVars:  append([]string(nil), res.ReferencedEnvVars...),
	}, nil
}

// ComposeRevision performs 1-way JSON -> YAML compilation and validates/persists when dry_run is false.
func (h *Handler) ComposeRevision(ctx context.Context, req *fleetconfigv1.ComposeRevisionRequest) (*fleetconfigv1.ComposeRevisionResponse, error) {
	if req == nil {
		return nil, mapError(fmt.Errorf("%w: request is required", domain.ErrInvalidRequest))
	}
	var actorID string
	if !req.GetDryRun() {
		actor, err := requireActorContext(ctx)
		if err != nil {
			return nil, err
		}
		actorID = actor.ActorID
	}
	res, err := h.compose.Execute(ctx, usecase.ComposeRevisionRequest{
		ComposerJSON: req.GetComposerJson(),
		DryRun:       req.GetDryRun(),
		Name:         req.GetName(),
		Description:  req.GetDescription(),
		ActorID:      actorID,
	})
	if err != nil {
		return nil, mapError(err)
	}
	resp := &fleetconfigv1.ComposeRevisionResponse{
		Valid:              res.Valid,
		RawYaml:            res.RawYAML,
		RequiredComponents: toProtoComponents(res.RequiredComponents),
		Diagnostics:        res.Diagnostics,
		Deduplicated:       res.Deduplicated,
		ReferencedEnvVars:  append([]string(nil), res.ReferencedEnvVars...),
	}
	if res.Revision != nil {
		resp.Revision = toProtoRevision(*res.Revision)
	}
	return resp, nil
}

// CreateConfiguration creates a 2-tier Configuration and Revision v1 atomically.
func (h *Handler) CreateConfiguration(ctx context.Context, req *fleetconfigv1.CreateConfigurationRequest) (*fleetconfigv1.CreateConfigurationResponse, error) {
	actor, err := requireActorContext(ctx)
	if err != nil {
		return nil, err
	}
	if req == nil {
		return nil, mapError(fmt.Errorf("%w: request is required", domain.ErrInvalidRequest))
	}
	detail, err := h.configs.Create(ctx, usecase.CreateConfigurationRequest{
		Name:         req.GetName(),
		Description:  req.GetDescription(),
		Platform:     req.GetPlatform(),
		ChangeNote:   req.GetChangeNote(),
		RawYAML:      req.GetRawYaml(),
		ComposerJSON: req.GetComposerJson(),
		ActorID:      actor.ActorID,
	})
	if err != nil {
		return nil, mapError(err)
	}
	return &fleetconfigv1.CreateConfigurationResponse{
		Configuration: toProtoConfigurationDetail(detail),
	}, nil
}

// ListConfigurations returns cursor-paginated 2-tier Configuration summaries.
func (h *Handler) ListConfigurations(ctx context.Context, req *fleetconfigv1.ListConfigurationsRequest) (*fleetconfigv1.ListConfigurationsResponse, error) {
	if req == nil {
		req = &fleetconfigv1.ListConfigurationsRequest{}
	}
	source, err := fromProtoSource(req.GetSource())
	if err != nil {
		return nil, mapError(err)
	}
	page, err := h.configs.List(ctx, port.ConfigurationListQuery{
		Cursor:   req.GetCursor(),
		Limit:    int(req.GetLimit()),
		Platform: req.GetPlatform(),
		Source:   source,
		Search:   req.GetSearch(),
	})
	if err != nil {
		return nil, mapError(err)
	}
	items := make([]*fleetconfigv1.ConfigurationSummary, 0, len(page.Items))
	for _, cfg := range page.Items {
		items = append(items, toProtoConfigurationSummary(cfg))
	}
	return &fleetconfigv1.ListConfigurationsResponse{
		Items:      items,
		NextCursor: page.NextCursor,
	}, nil
}

// GetConfiguration reads a Configuration and its latest immutable Revision.
func (h *Handler) GetConfiguration(ctx context.Context, req *fleetconfigv1.GetConfigurationRequest) (*fleetconfigv1.GetConfigurationResponse, error) {
	if req == nil {
		return nil, mapError(fmt.Errorf("%w: request is required", domain.ErrInvalidRequest))
	}
	detail, err := h.configs.Get(ctx, req.GetConfigId())
	if err != nil {
		return nil, mapError(err)
	}
	return &fleetconfigv1.GetConfigurationResponse{
		Configuration: toProtoConfigurationDetail(detail),
	}, nil
}

// UpdateConfiguration updates name and/or description without creating a new Revision.
func (h *Handler) UpdateConfiguration(ctx context.Context, req *fleetconfigv1.UpdateConfigurationRequest) (*fleetconfigv1.UpdateConfigurationResponse, error) {
	actor, err := requireActorContext(ctx)
	if err != nil {
		return nil, err
	}
	if req == nil {
		return nil, mapError(fmt.Errorf("%w: request is required", domain.ErrInvalidRequest))
	}
	updateReq := usecase.UpdateConfigurationRequest{
		ConfigID:         req.GetConfigId(),
		HasName:          req.Name != nil,
		Name:             req.GetName(),
		HasDescription:   req.Description != nil,
		Description:      req.GetDescription(),
		ClearDescription: req.GetClearDescription(),
		ActorID:          actor.ActorID,
	}
	cfg, err := h.configs.Update(ctx, updateReq)
	if err != nil {
		return nil, mapError(err)
	}
	return &fleetconfigv1.UpdateConfigurationResponse{
		Configuration: toProtoConfigurationSummary(cfg),
	}, nil
}

// ListConfigurationRevisions returns version DESC paginated summaries for one Configuration.
func (h *Handler) ListConfigurationRevisions(ctx context.Context, req *fleetconfigv1.ListConfigurationRevisionsRequest) (*fleetconfigv1.ListConfigurationRevisionsResponse, error) {
	if req == nil {
		return nil, mapError(fmt.Errorf("%w: request is required", domain.ErrInvalidRequest))
	}
	page, err := h.configs.ListRevisions(ctx, port.ConfigurationRevisionListQuery{
		ConfigID: req.GetConfigId(),
		Cursor:   req.GetCursor(),
		Limit:    int(req.GetLimit()),
	})
	if err != nil {
		return nil, mapError(err)
	}
	items := make([]*fleetconfigv1.ConfigurationRevisionSummary, 0, len(page.Items))
	for _, rev := range page.Items {
		items = append(items, toProtoConfigurationRevisionSummary(rev))
	}
	return &fleetconfigv1.ListConfigurationRevisionsResponse{
		Items:      items,
		NextCursor: page.NextCursor,
	}, nil
}

// CreateConfigurationRevision appends Revision v(n+1) (or deduplicates against latest).
func (h *Handler) CreateConfigurationRevision(ctx context.Context, req *fleetconfigv1.CreateConfigurationRevisionRequest) (*fleetconfigv1.CreateConfigurationRevisionResponse, error) {
	actor, err := requireActorContext(ctx)
	if err != nil {
		return nil, err
	}
	if req == nil {
		return nil, mapError(fmt.Errorf("%w: request is required", domain.ErrInvalidRequest))
	}
	res, err := h.configs.CreateRevision(ctx, usecase.CreateConfigurationRevisionRequest{
		ConfigID:     req.GetConfigId(),
		RawYAML:      req.GetRawYaml(),
		ComposerJSON: req.GetComposerJson(),
		ChangeNote:   req.GetChangeNote(),
		ActorID:      actor.ActorID,
	})
	if err != nil {
		return nil, mapError(err)
	}
	return &fleetconfigv1.CreateConfigurationRevisionResponse{
		Revision:     toProtoConfigurationRevision(res.Revision),
		Deduplicated: res.Deduplicated,
	}, nil
}

func isSecretBranchError(err error) bool {
	return err != nil && errors.Is(err, domain.ErrSecretLiteralDetected(""))
}

func toProtoRevision(rev domain.Revision) *fleetconfigv1.Revision {
	return &fleetconfigv1.Revision{
		RevisionId:         rev.RevisionID,
		ConfigId:           rev.ConfigID,
		Version:            rev.Version,
		Name:               rev.Name,
		Sha256:             rev.SHA256,
		RawYaml:            rev.RawYAML,
		RequiredComponents: toProtoComponents(rev.RequiredComponents),
		Source:             toProtoSource(rev.Source),
		Status:             toProtoStatus(rev.Status),
		Description:        rev.Description,
		ChangeNote:         rev.ChangeNote,
		CreatedBy:          rev.CreatedBy,
		CreatedAt:          timestamppb.New(rev.CreatedAt),
		ReferencedEnvVars:  append([]string(nil), rev.ReferencedEnvVars...),
	}
}

func toProtoRevisionSummary(rev domain.Revision) *fleetconfigv1.RevisionSummary {
	return &fleetconfigv1.RevisionSummary{
		RevisionId:         rev.RevisionID,
		ConfigId:           rev.ConfigID,
		Version:            rev.Version,
		Name:               rev.Name,
		Sha256:             rev.SHA256,
		RequiredComponents: toProtoComponents(rev.RequiredComponents),
		Source:             toProtoSource(rev.Source),
		Status:             toProtoStatus(rev.Status),
		Description:        rev.Description,
		ChangeNote:         rev.ChangeNote,
		CreatedBy:          rev.CreatedBy,
		CreatedAt:          timestamppb.New(rev.CreatedAt),
	}
}

func toProtoConfigurationSummary(cfg domain.Configuration) *fleetconfigv1.ConfigurationSummary {
	return &fleetconfigv1.ConfigurationSummary{
		ConfigId:                 cfg.ConfigID,
		Name:                     cfg.Name,
		Description:              cfg.Description,
		Platform:                 cfg.Platform,
		LatestVersion:            cfg.LatestVersion,
		LatestRevisionId:         cfg.LatestRevisionID,
		LatestRevisionSha256:     cfg.LatestRevisionSHA256,
		LatestSource:             toProtoSource(cfg.LatestSource),
		LatestRequiredComponents: toProtoComponents(cfg.LatestRequiredComponents),
		CreatedBy:                cfg.CreatedBy,
		CreatedAt:                timestamppb.New(cfg.CreatedAt),
		UpdatedAt:                timestamppb.New(cfg.UpdatedAt),
	}
}

func toProtoConfigurationRevisionSummary(rev domain.Revision) *fleetconfigv1.ConfigurationRevisionSummary {
	return &fleetconfigv1.ConfigurationRevisionSummary{
		RevisionId:         rev.RevisionID,
		ConfigId:           rev.ConfigID,
		Version:            rev.Version,
		Sha256:             rev.SHA256,
		RequiredComponents: toProtoComponents(rev.RequiredComponents),
		Source:             toProtoSource(rev.Source),
		Status:             toProtoStatus(rev.Status),
		ChangeNote:         rev.ChangeNote,
		CreatedBy:          rev.CreatedBy,
		CreatedAt:          timestamppb.New(rev.CreatedAt),
	}
}

func toProtoConfigurationRevision(rev domain.Revision) *fleetconfigv1.ConfigurationRevision {
	return &fleetconfigv1.ConfigurationRevision{
		RevisionId:         rev.RevisionID,
		ConfigId:           rev.ConfigID,
		Version:            rev.Version,
		Sha256:             rev.SHA256,
		RawYaml:            rev.RawYAML,
		RequiredComponents: toProtoComponents(rev.RequiredComponents),
		ReferencedEnvVars:  append([]string(nil), rev.ReferencedEnvVars...),
		Source:             toProtoSource(rev.Source),
		Status:             toProtoStatus(rev.Status),
		ChangeNote:         rev.ChangeNote,
		CreatedBy:          rev.CreatedBy,
		CreatedAt:          timestamppb.New(rev.CreatedAt),
	}
}

func toProtoConfigurationDetail(detail usecase.ConfigurationDetail) *fleetconfigv1.ConfigurationDetail {
	cfg := detail.Configuration
	return &fleetconfigv1.ConfigurationDetail{
		ConfigId:       cfg.ConfigID,
		Name:           cfg.Name,
		Description:    cfg.Description,
		Platform:       cfg.Platform,
		LatestVersion:  cfg.LatestVersion,
		CreatedBy:      cfg.CreatedBy,
		CreatedAt:      timestamppb.New(cfg.CreatedAt),
		UpdatedAt:      timestamppb.New(cfg.UpdatedAt),
		LatestRevision: toProtoConfigurationRevision(detail.LatestRevision),
	}
}

func toProtoComponents(items []domain.ComponentRef) []*fleetconfigv1.ComponentRef {
	out := make([]*fleetconfigv1.ComponentRef, 0, len(items))
	for _, c := range items {
		out = append(out, &fleetconfigv1.ComponentRef{
			Kind: c.Kind,
			Type: c.Type,
		})
	}
	return out
}

func toProtoSource(src domain.RevisionSource) fleetconfigv1.RevisionSource {
	switch src {
	case domain.RevisionSourceRawYAML:
		return fleetconfigv1.RevisionSource_REVISION_SOURCE_RAW_YAML
	case domain.RevisionSourceComposer:
		return fleetconfigv1.RevisionSource_REVISION_SOURCE_COMPOSER
	default:
		return fleetconfigv1.RevisionSource_REVISION_SOURCE_UNSPECIFIED
	}
}

func fromProtoSource(src fleetconfigv1.RevisionSource) (domain.RevisionSource, error) {
	switch src {
	case fleetconfigv1.RevisionSource_REVISION_SOURCE_UNSPECIFIED:
		return "", nil
	case fleetconfigv1.RevisionSource_REVISION_SOURCE_RAW_YAML:
		return domain.RevisionSourceRawYAML, nil
	case fleetconfigv1.RevisionSource_REVISION_SOURCE_COMPOSER:
		return domain.RevisionSourceComposer, nil
	default:
		return "", fmt.Errorf("%w: unsupported revision source", domain.ErrInvalidRequest)
	}
}

func toProtoStatus(st domain.RevisionStatus) fleetconfigv1.RevisionStatus {
	if st == domain.RevisionStatusValidated {
		return fleetconfigv1.RevisionStatus_REVISION_STATUS_VALIDATED
	}
	return fleetconfigv1.RevisionStatus_REVISION_STATUS_UNSPECIFIED
}
