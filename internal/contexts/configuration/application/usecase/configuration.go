package usecase

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
)

// CreateConfigurationRequest captures inputs to create a 2-tier Configuration and Revision v1.
type CreateConfigurationRequest struct {
	Name         string
	Description  string
	Platform     string
	ChangeNote   string
	RawYAML      string
	ComposerJSON string
	ActorID      string
}

// ConfigurationDetail pairs Configuration metadata with its full latest Revision.
type ConfigurationDetail struct {
	Configuration  domain.Configuration
	LatestRevision domain.Revision
}

// UpdateConfigurationRequest captures metadata-only updates (name/description).
type UpdateConfigurationRequest struct {
	ConfigID         string
	HasName          bool
	Name             string
	HasDescription   bool
	Description      string
	ClearDescription bool
	ActorID          string
}

// CreateConfigurationRevisionRequest appends Revision v(n+1) to an existing Configuration.
type CreateConfigurationRevisionRequest struct {
	ConfigID     string
	RawYAML      string
	ComposerJSON string
	ChangeNote   string
	ActorID      string
}

// ConfigurationUseCase implements 2-tier Configuration CRUD and versioned Revisions.
type ConfigurationUseCase struct {
	ConfigStore  port.ConfigurationStore
	RevStore     port.RevisionStore
	Catalog      port.CatalogRepository
	Compiler     port.ComposerCompiler
	Guard        port.SecretGuard
	PathGuard    port.PathGuard
	Extractor    port.ComponentExtractor
	Validator    port.ConfigValidator
	MaxYAMLBytes int
	Now          func() time.Time
}

func (uc ConfigurationUseCase) nowUTC() time.Time {
	if uc.Now != nil {
		return uc.Now().UTC()
	}
	return time.Now().UTC()
}

// Create validates input, compiles (if Composer), cross-checks component platforms
// against catalog.v0.2.0.json, validates with otelcol, and persists Config + v1 atomically.
func (uc ConfigurationUseCase) Create(ctx context.Context, req CreateConfigurationRequest) (ConfigurationDetail, error) {
	if ctx == nil {
		return ConfigurationDetail{}, fmt.Errorf("%w: context is required", domain.ErrInvalidRequest)
	}
	if uc.ConfigStore == nil || uc.Guard == nil || uc.Extractor == nil || uc.Validator == nil {
		return ConfigurationDetail{}, fmt.Errorf("%w: configuration dependencies are incomplete", domain.ErrStoreUnavailable)
	}
	if err := domain.ValidateActorID(req.ActorID); err != nil {
		return ConfigurationDetail{}, err
	}
	name, nameNorm, err := domain.NormalizeConfigurationName(req.Name)
	if err != nil {
		return ConfigurationDetail{}, err
	}
	description, err := domain.NormalizeConfigurationDescription(req.Description)
	if err != nil {
		return ConfigurationDetail{}, err
	}
	platform, err := domain.NormalizeAndValidatePlatform(req.Platform)
	if err != nil {
		return ConfigurationDetail{}, err
	}
	changeNote, err := domain.NormalizeChangeNote(req.ChangeNote)
	if err != nil {
		return ConfigurationDetail{}, err
	}

	normalized, envVars, components, source, err := uc.prepareAndValidateContent(ctx, platform, req.RawYAML, req.ComposerJSON)
	if err != nil {
		return ConfigurationDetail{}, err
	}

	cfgID, err := domain.NewConfigID()
	if err != nil {
		return ConfigurationDetail{}, fmt.Errorf("%w: %v", domain.ErrStoreUnavailable, err)
	}
	revID, err := domain.NewRevisionID()
	if err != nil {
		return ConfigurationDetail{}, fmt.Errorf("%w: %v", domain.ErrStoreUnavailable, err)
	}
	now := uc.nowUTC()
	sha := domain.ComputeSHA256(normalized)
	userEnvVars := domain.FilterUserEnvVars(envVars)

	rev := domain.Revision{
		RevisionID:         revID,
		ConfigID:           cfgID,
		Version:            1,
		Name:               name,
		SHA256:             sha,
		RawYAML:            normalized,
		RequiredComponents: components,
		ReferencedEnvVars:  userEnvVars,
		Source:             source,
		Status:             domain.RevisionStatusValidated,
		Description:        changeNote,
		ChangeNote:         changeNote,
		CreatedBy:          req.ActorID,
		CreatedAt:          now,
	}
	cfg := domain.Configuration{
		ConfigID:                 cfgID,
		Name:                     name,
		NameNormalized:           nameNorm,
		Description:              description,
		Platform:                 platform,
		LatestVersion:            1,
		LatestRevisionID:         revID,
		LatestRevisionSHA256:     sha,
		LatestSource:             source,
		LatestRequiredComponents: components,
		CreatedBy:                req.ActorID,
		CreatedAt:                now,
		UpdatedAt:                now,
	}

	storedCfg, storedRev, err := uc.ConfigStore.CreateWithInitialRevision(ctx, cfg, rev)
	if err != nil {
		return ConfigurationDetail{}, err
	}
	if len(storedRev.ReferencedEnvVars) == 0 && len(userEnvVars) > 0 {
		storedRev.ReferencedEnvVars = append([]string(nil), userEnvVars...)
	}
	return ConfigurationDetail{Configuration: storedCfg, LatestRevision: storedRev}, nil
}

// Get loads a Configuration together with its full latest Revision.
func (uc ConfigurationUseCase) Get(ctx context.Context, configID string) (ConfigurationDetail, error) {
	if ctx == nil {
		return ConfigurationDetail{}, fmt.Errorf("%w: context is required", domain.ErrInvalidRequest)
	}
	if uc.ConfigStore == nil || uc.RevStore == nil {
		return ConfigurationDetail{}, fmt.Errorf("%w: configuration stores are not configured", domain.ErrStoreUnavailable)
	}
	if !domain.IsValidUUID(configID) {
		return ConfigurationDetail{}, fmt.Errorf("%w: config_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	cfg, err := uc.ConfigStore.GetByID(ctx, configID)
	if err != nil {
		return ConfigurationDetail{}, err
	}
	rev, err := uc.RevStore.GetByID(ctx, cfg.LatestRevisionID)
	if err != nil {
		return ConfigurationDetail{}, err
	}
	if uc.Guard != nil && rev.RawYAML != "" {
		if envVars, checkErr := uc.Guard.Check(rev.RawYAML); checkErr == nil {
			rev.ReferencedEnvVars = domain.FilterUserEnvVars(envVars)
		}
	}
	return ConfigurationDetail{Configuration: cfg, LatestRevision: rev}, nil
}

// List returns cursor-paginated Configuration summaries filtered by optional platform/source/search.
func (uc ConfigurationUseCase) List(ctx context.Context, query port.ConfigurationListQuery) (port.ConfigurationPage, error) {
	if ctx == nil {
		return port.ConfigurationPage{}, fmt.Errorf("%w: context is required", domain.ErrInvalidRequest)
	}
	if uc.ConfigStore == nil {
		return port.ConfigurationPage{}, fmt.Errorf("%w: configuration store is not configured", domain.ErrStoreUnavailable)
	}
	if query.Limit == 0 {
		query.Limit = domain.DefaultConfigListLimit
	}
	if query.Limit < 1 || query.Limit > domain.MaxConfigListLimit {
		return port.ConfigurationPage{}, fmt.Errorf("%w: limit must be between 1 and %d", domain.ErrInvalidRequest, domain.MaxConfigListLimit)
	}
	if query.Platform != "" {
		p, err := domain.NormalizeAndValidatePlatform(query.Platform)
		if err != nil {
			return port.ConfigurationPage{}, err
		}
		query.Platform = p
	}
	if query.Source != "" && query.Source != domain.RevisionSourceRawYAML && query.Source != domain.RevisionSourceComposer {
		return port.ConfigurationPage{}, fmt.Errorf("%w: unsupported source filter", domain.ErrInvalidRequest)
	}
	query.Search = strings.TrimSpace(query.Search)
	if utf8.RuneCountInString(query.Search) > domain.MaxSearchQueryRunes {
		return port.ConfigurationPage{}, fmt.Errorf("%w: search exceeds %d characters", domain.ErrInvalidRequest, domain.MaxSearchQueryRunes)
	}
	return uc.ConfigStore.List(ctx, query)
}

// Update changes Configuration name and/or description without creating a new Revision.
func (uc ConfigurationUseCase) Update(ctx context.Context, req UpdateConfigurationRequest) (domain.Configuration, error) {
	if ctx == nil {
		return domain.Configuration{}, fmt.Errorf("%w: context is required", domain.ErrInvalidRequest)
	}
	if uc.ConfigStore == nil {
		return domain.Configuration{}, fmt.Errorf("%w: configuration store is not configured", domain.ErrStoreUnavailable)
	}
	if err := domain.ValidateActorID(req.ActorID); err != nil {
		return domain.Configuration{}, err
	}
	if !domain.IsValidUUID(req.ConfigID) {
		return domain.Configuration{}, fmt.Errorf("%w: config_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	if !req.HasName && !req.HasDescription && !req.ClearDescription {
		return domain.Configuration{}, fmt.Errorf("%w: at least one of name or description is required", domain.ErrInvalidRequest)
	}

	patch := port.ConfigurationUpdatePatch{
		HasName:          req.HasName,
		HasDescription:   req.HasDescription,
		ClearDescription: req.ClearDescription,
		UpdatedAt:        uc.nowUTC(),
	}
	if req.HasName {
		name, norm, err := domain.NormalizeConfigurationName(req.Name)
		if err != nil {
			return domain.Configuration{}, err
		}
		patch.Name = name
		patch.NameNormalized = norm
	}
	if req.HasDescription && !req.ClearDescription {
		desc, err := domain.NormalizeConfigurationDescription(req.Description)
		if err != nil {
			return domain.Configuration{}, err
		}
		if desc == "" {
			patch.ClearDescription = true
		} else {
			patch.Description = desc
		}
	}
	return uc.ConfigStore.UpdateMetadata(ctx, req.ConfigID, patch)
}

// ListRevisions returns version DESC summaries for one Configuration.
func (uc ConfigurationUseCase) ListRevisions(ctx context.Context, query port.ConfigurationRevisionListQuery) (port.RevisionPage, error) {
	if ctx == nil {
		return port.RevisionPage{}, fmt.Errorf("%w: context is required", domain.ErrInvalidRequest)
	}
	if uc.ConfigStore == nil {
		return port.RevisionPage{}, fmt.Errorf("%w: configuration store is not configured", domain.ErrStoreUnavailable)
	}
	if !domain.IsValidUUID(query.ConfigID) {
		return port.RevisionPage{}, fmt.Errorf("%w: config_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	if query.Limit == 0 {
		query.Limit = domain.DefaultListLimit
	}
	if query.Limit < 1 || query.Limit > domain.MaxListLimit {
		return port.RevisionPage{}, fmt.Errorf("%w: limit must be between 1 and %d", domain.ErrInvalidRequest, domain.MaxListLimit)
	}
	if _, err := uc.ConfigStore.GetByID(ctx, query.ConfigID); err != nil {
		return port.RevisionPage{}, err
	}
	return uc.ConfigStore.ListRevisionsByConfig(ctx, query)
}

// CreateRevision validates content against the parent Configuration's immutable
// platform and appends v(n+1) unless SHA-256 matches the current latest_revision.
func (uc ConfigurationUseCase) CreateRevision(ctx context.Context, req CreateConfigurationRevisionRequest) (CreateRevisionResult, error) {
	if ctx == nil {
		return CreateRevisionResult{}, fmt.Errorf("%w: context is required", domain.ErrInvalidRequest)
	}
	if uc.ConfigStore == nil || uc.Guard == nil || uc.Extractor == nil || uc.Validator == nil {
		return CreateRevisionResult{}, fmt.Errorf("%w: configuration dependencies are incomplete", domain.ErrStoreUnavailable)
	}
	if err := domain.ValidateActorID(req.ActorID); err != nil {
		return CreateRevisionResult{}, err
	}
	if !domain.IsValidUUID(req.ConfigID) {
		return CreateRevisionResult{}, fmt.Errorf("%w: config_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	changeNote, err := domain.NormalizeChangeNote(req.ChangeNote)
	if err != nil {
		return CreateRevisionResult{}, err
	}

	cfg, err := uc.ConfigStore.GetByID(ctx, req.ConfigID)
	if err != nil {
		return CreateRevisionResult{}, err
	}
	normalized, envVars, components, source, err := uc.prepareAndValidateContent(ctx, cfg.Platform, req.RawYAML, req.ComposerJSON)
	if err != nil {
		return CreateRevisionResult{}, err
	}

	revID, err := domain.NewRevisionID()
	if err != nil {
		return CreateRevisionResult{}, fmt.Errorf("%w: %v", domain.ErrStoreUnavailable, err)
	}
	userEnvVars := domain.FilterUserEnvVars(envVars)
	rev := domain.Revision{
		RevisionID:         revID,
		ConfigID:           cfg.ConfigID,
		Name:               cfg.Name,
		SHA256:             domain.ComputeSHA256(normalized),
		RawYAML:            normalized,
		RequiredComponents: components,
		ReferencedEnvVars:  userEnvVars,
		Source:             source,
		Status:             domain.RevisionStatusValidated,
		Description:        changeNote,
		ChangeNote:         changeNote,
		CreatedBy:          req.ActorID,
		CreatedAt:          uc.nowUTC(),
	}

	stored, deduplicated, err := uc.ConfigStore.AppendRevisionIfChanged(ctx, cfg.ConfigID, rev)
	if err != nil {
		return CreateRevisionResult{}, err
	}
	if len(stored.ReferencedEnvVars) == 0 && len(userEnvVars) > 0 {
		stored.ReferencedEnvVars = append([]string(nil), userEnvVars...)
	}
	return CreateRevisionResult{Revision: stored, Deduplicated: deduplicated}, nil
}

func (uc ConfigurationUseCase) prepareAndValidateContent(
	ctx context.Context,
	platform string,
	rawYAMLInput string,
	composerJSON string,
) (normalized string, envVars []string, components []domain.ComponentRef, source domain.RevisionSource, err error) {
	hasYAML := strings.TrimSpace(rawYAMLInput) != ""
	hasComposer := strings.TrimSpace(composerJSON) != ""
	if hasYAML == hasComposer {
		return "", nil, nil, "", fmt.Errorf("%w: provide exactly one of raw_yaml or composer_json", domain.ErrInvalidRequest)
	}

	maxBytes := uc.MaxYAMLBytes
	if maxBytes <= 0 {
		maxBytes = domain.DefaultMaxYAMLBytes
	}

	rawYAML := rawYAMLInput
	source = domain.RevisionSourceRawYAML
	if hasComposer {
		if uc.Compiler == nil {
			return "", nil, nil, "", fmt.Errorf("%w: composer compiler is unavailable", domain.ErrValidatorUnavailable)
		}
		if !utf8.ValidString(composerJSON) || len(composerJSON) > maxBytes {
			return "", nil, nil, "", fmt.Errorf("%w: composer_json must be valid UTF-8 and <= %d bytes", domain.ErrInvalidRequest, maxBytes)
		}
		rawYAML, err = uc.Compiler.Compile(ctx, composerJSON)
		if err != nil {
			return "", nil, nil, "", err
		}
		source = domain.RevisionSourceComposer
	}

	if err := domain.ValidateRawYAMLInput(rawYAML, maxBytes); err != nil {
		return "", nil, nil, "", err
	}
	normalized, envVars, components, err = runInspectionPipeline(uc.Guard, uc.PathGuard, uc.Extractor, rawYAML)
	if err != nil {
		return "", nil, nil, "", err
	}
	if uc.Catalog != nil {
		lookup := func(kind, typ string) (domain.CatalogComponent, bool) {
			return uc.Catalog.LookupComponent(ctx, kind, typ)
		}
		if err := domain.ValidateComponentPlatforms(platform, components, lookup); err != nil {
			return "", nil, nil, "", err
		}
	}
	valRes, err := uc.Validator.Validate(ctx, normalized, envVars)
	if err != nil {
		return "", nil, nil, "", err
	}
	if !valRes.Valid {
		return "", nil, nil, "", &ValidationError{Diagnostics: valRes.Diagnostics}
	}
	return normalized, envVars, components, source, nil
}

func persistLegacyViaConfigStore(
	ctx context.Context,
	cfgStore port.ConfigurationStore,
	revStore port.RevisionStore,
	rev domain.Revision,
) (domain.Revision, bool, error) {
	if existing, ok, err := revStore.FindBySHA256(ctx, rev.SHA256); err != nil {
		return domain.Revision{}, false, err
	} else if ok {
		return existing, true, nil
	}

	cfgID, err := domain.NewConfigID()
	if err != nil {
		return domain.Revision{}, false, fmt.Errorf("%w: %v", domain.ErrStoreUnavailable, err)
	}
	shaPrefix := rev.SHA256
	if len(shaPrefix) > 7 {
		shaPrefix = shaPrefix[:7]
	}
	baseName := strings.TrimSpace(rev.Name)
	if baseName == "" {
		baseName = "legacy-" + shaPrefix
	}
	name, nameNorm, err := domain.NormalizeConfigurationName(baseName)
	if err != nil {
		return domain.Revision{}, false, err
	}
	platform := domain.InferPlatformFromComponents(rev.RequiredComponents, name)
	rev.ConfigID = cfgID
	rev.Version = 1
	rev.ChangeNote = rev.Description
	rev.Name = name

	cfg := domain.Configuration{
		ConfigID:                 cfgID,
		Name:                     name,
		NameNormalized:           nameNorm,
		Description:              rev.Description,
		Platform:                 platform,
		LatestVersion:            1,
		LatestRevisionID:         rev.RevisionID,
		LatestRevisionSHA256:     rev.SHA256,
		LatestSource:             rev.Source,
		LatestRequiredComponents: rev.RequiredComponents,
		CreatedBy:                rev.CreatedBy,
		CreatedAt:                rev.CreatedAt,
		UpdatedAt:                rev.CreatedAt,
	}

	_, storedRev, err := cfgStore.CreateWithInitialRevision(ctx, cfg, rev)
	if errors.Is(err, domain.ErrConfigurationNameConflict) {
		if existing, ok, findErr := revStore.FindBySHA256(ctx, rev.SHA256); findErr != nil {
			return domain.Revision{}, false, findErr
		} else if ok {
			return existing, true, nil
		}
		suffix := "-" + shaPrefix
		altBase := name
		if utf8.RuneCountInString(altBase)+len(suffix) > domain.MaxNameRunes {
			runes := []rune(altBase)
			altBase = string(runes[:domain.MaxNameRunes-len(suffix)])
		}
		altName, altNorm, nErr := domain.NormalizeConfigurationName(altBase + suffix)
		if nErr != nil {
			return domain.Revision{}, false, err
		}
		cfg.Name = altName
		cfg.NameNormalized = altNorm
		rev.Name = altName
		_, storedRev, err = cfgStore.CreateWithInitialRevision(ctx, cfg, rev)
	}
	if err != nil {
		return domain.Revision{}, false, err
	}
	return storedRev, false, nil
}
