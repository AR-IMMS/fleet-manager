package usecase

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
)

// ComposeRevisionRequest captures 1-way Composer compilation (and optional persistence) inputs.
type ComposeRevisionRequest struct {
	ComposerJSON string
	DryRun       bool
	Name         string
	Description  string
	ActorID      string
}

// ComposeRevisionResult captures the compiled OTel YAML, diagnostics, and optional saved revision.
type ComposeRevisionResult struct {
	Valid              bool
	RawYAML            string
	RequiredComponents []domain.ComponentRef
	ReferencedEnvVars  []string
	Diagnostics        []string
	Revision           *domain.Revision
	Deduplicated       bool
}

// ComposeRevisionUseCase performs 1-way JSON -> YAML compilation, Secret Guard inspection,
// native otelcol validation, and optional SHA-256 deduplicated persistence.
type ComposeRevisionUseCase struct {
	Compiler     port.ComposerCompiler
	Guard        port.SecretGuard
	PathGuard    port.PathGuard
	Extractor    port.ComponentExtractor
	Validator    port.ConfigValidator
	Store        port.RevisionStore
	ConfigStore  port.ConfigurationStore
	MaxYAMLBytes int
	Now          func() time.Time
}

// Execute compiles Composer JSON into OTel YAML, validates it, and persists if DryRun is false.
func (uc ComposeRevisionUseCase) Execute(ctx context.Context, req ComposeRevisionRequest) (ComposeRevisionResult, error) {
	if ctx == nil {
		return ComposeRevisionResult{}, fmt.Errorf("%w: context is required", domain.ErrInvalidRequest)
	}
	if uc.Compiler == nil || uc.Guard == nil || uc.Extractor == nil || uc.Validator == nil {
		return ComposeRevisionResult{}, fmt.Errorf("%w: composer dependencies are incomplete", domain.ErrValidatorUnavailable)
	}
	if !req.DryRun && uc.Store == nil {
		return ComposeRevisionResult{}, fmt.Errorf("%w: configuration revision store is unavailable", domain.ErrStoreUnavailable)
	}

	maxBytes := uc.MaxYAMLBytes
	if maxBytes <= 0 {
		maxBytes = domain.DefaultMaxYAMLBytes
	}
	if strings.TrimSpace(req.ComposerJSON) == "" {
		return ComposeRevisionResult{}, fmt.Errorf("%w: composer_json is required", domain.ErrInvalidRequest)
	}
	if !utf8.ValidString(req.ComposerJSON) {
		return ComposeRevisionResult{}, fmt.Errorf("%w: composer_json must be valid UTF-8", domain.ErrInvalidRequest)
	}
	if len(req.ComposerJSON) > maxBytes {
		return ComposeRevisionResult{}, fmt.Errorf("%w: composer_json exceeds max size of %d bytes", domain.ErrInvalidRequest, maxBytes)
	}

	name, err := domain.NormalizeAndValidateRevisionName(req.Name)
	if err != nil {
		return ComposeRevisionResult{}, err
	}
	var description string
	if !req.DryRun {
		if err := domain.ValidateActorID(req.ActorID); err != nil {
			return ComposeRevisionResult{}, err
		}
		description = strings.TrimSpace(req.Description)
		if !utf8.ValidString(description) || utf8.RuneCountInString(description) > domain.MaxDescriptionRunes {
			return ComposeRevisionResult{}, fmt.Errorf("%w: description exceeds %d characters or is invalid UTF-8", domain.ErrInvalidRequest, domain.MaxDescriptionRunes)
		}
	}

	rawYAML, err := uc.Compiler.Compile(ctx, req.ComposerJSON)
	if err != nil {
		return ComposeRevisionResult{}, err
	}
	if err := domain.ValidateRawYAMLInput(rawYAML, maxBytes); err != nil {
		return ComposeRevisionResult{}, err
	}

	normalized, envVars, components, err := runInspectionPipeline(uc.Guard, uc.PathGuard, uc.Extractor, rawYAML)
	if err != nil {
		return ComposeRevisionResult{}, err
	}
	valRes, err := uc.Validator.Validate(ctx, normalized, envVars)
	if err != nil {
		return ComposeRevisionResult{}, err
	}

	userEnvVars := domain.FilterUserEnvVars(envVars)
	if req.DryRun {
		return ComposeRevisionResult{
			Valid:              valRes.Valid,
			RawYAML:            normalized,
			RequiredComponents: components,
			ReferencedEnvVars:  userEnvVars,
			Diagnostics:        valRes.Diagnostics,
		}, nil
	}
	if !valRes.Valid {
		return ComposeRevisionResult{}, &ValidationError{Diagnostics: valRes.Diagnostics}
	}

	revID, err := domain.NewRevisionID()
	if err != nil {
		return ComposeRevisionResult{}, fmt.Errorf("%w: %v", domain.ErrStoreUnavailable, err)
	}
	nowFn := uc.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}

	rev := domain.Revision{
		RevisionID:         revID,
		Name:               name,
		SHA256:             domain.ComputeSHA256(normalized),
		RawYAML:            normalized,
		RequiredComponents: components,
		ReferencedEnvVars:  userEnvVars,
		Source:             domain.RevisionSourceComposer,
		Status:             domain.RevisionStatusValidated,
		Description:        description,
		CreatedBy:          req.ActorID,
		CreatedAt:          nowFn().UTC(),
	}
	var (
		stored       domain.Revision
		deduplicated bool
	)
	if uc.ConfigStore != nil {
		stored, deduplicated, err = persistLegacyViaConfigStore(ctx, uc.ConfigStore, uc.Store, rev)
	} else {
		stored, deduplicated, err = uc.Store.CreateOrGetBySHA256(ctx, rev)
	}
	if err != nil {
		return ComposeRevisionResult{}, err
	}
	if len(stored.ReferencedEnvVars) == 0 && len(userEnvVars) > 0 {
		stored.ReferencedEnvVars = append([]string(nil), userEnvVars...)
	}
	return ComposeRevisionResult{
		Valid:              true,
		RawYAML:            stored.RawYAML,
		RequiredComponents: stored.RequiredComponents,
		ReferencedEnvVars:  userEnvVars,
		Revision:           &stored,
		Deduplicated:       deduplicated,
	}, nil
}
