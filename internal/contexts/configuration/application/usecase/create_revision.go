// Package usecase implements configuration revision creation, validation, and queries.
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

// ValidationError reports native OTel Collector validation failure details while
// wrapping domain.ErrInvalidConfig for uniform delivery error classification.
type ValidationError struct {
	Diagnostics []string
}

func (e *ValidationError) Error() string {
	if len(e.Diagnostics) == 0 {
		return domain.ErrInvalidConfig.Error()
	}
	return fmt.Sprintf("%s: %s", domain.ErrInvalidConfig.Error(), strings.Join(e.Diagnostics, "; "))
}

func (e *ValidationError) Unwrap() error {
	return domain.ErrInvalidConfig
}

// CreateRevisionRequest captures input for creating an immutable configuration revision.
type CreateRevisionRequest struct {
	RawYAML     string
	Name        string
	Description string
	ActorID     string
}

// CreateRevisionResult returns the stored revision and whether it matched an existing SHA-256.
type CreateRevisionResult struct {
	Revision     domain.Revision
	Deduplicated bool
}

// CreateRevisionUseCase runs Secret Guard -> Component Extraction -> Native OTel
// validation -> SHA-256 idempotent persistence.
type CreateRevisionUseCase struct {
	Guard        port.SecretGuard
	PathGuard    port.PathGuard
	Extractor    port.ComponentExtractor
	Validator    port.ConfigValidator
	Store        port.RevisionStore
	ConfigStore  port.ConfigurationStore
	MaxYAMLBytes int
	Now          func() time.Time
}

// Execute validates and persists an immutable configuration revision.
func (uc CreateRevisionUseCase) Execute(ctx context.Context, req CreateRevisionRequest) (CreateRevisionResult, error) {
	if ctx == nil {
		return CreateRevisionResult{}, fmt.Errorf("%w: context is required", domain.ErrInvalidRequest)
	}
	if uc.Guard == nil || uc.Extractor == nil || uc.Validator == nil || uc.Store == nil {
		return CreateRevisionResult{}, fmt.Errorf("%w: configuration dependencies are incomplete", domain.ErrStoreUnavailable)
	}
	if err := domain.ValidateActorID(req.ActorID); err != nil {
		return CreateRevisionResult{}, err
	}
	if err := domain.ValidateRawYAMLInput(req.RawYAML, uc.MaxYAMLBytes); err != nil {
		return CreateRevisionResult{}, err
	}
	name, err := domain.NormalizeAndValidateRevisionName(req.Name)
	if err != nil {
		return CreateRevisionResult{}, err
	}
	description := strings.TrimSpace(req.Description)
	if !utf8.ValidString(description) || utf8.RuneCountInString(description) > domain.MaxDescriptionRunes {
		return CreateRevisionResult{}, fmt.Errorf("%w: description exceeds %d characters or is invalid UTF-8", domain.ErrInvalidRequest, domain.MaxDescriptionRunes)
	}

	normalized, envVars, components, err := runInspectionPipeline(uc.Guard, uc.PathGuard, uc.Extractor, req.RawYAML)
	if err != nil {
		return CreateRevisionResult{}, err
	}
	valRes, err := uc.Validator.Validate(ctx, normalized, envVars)
	if err != nil {
		return CreateRevisionResult{}, err
	}
	if !valRes.Valid {
		return CreateRevisionResult{}, &ValidationError{Diagnostics: valRes.Diagnostics}
	}

	revID, err := domain.NewRevisionID()
	if err != nil {
		return CreateRevisionResult{}, fmt.Errorf("%w: %v", domain.ErrStoreUnavailable, err)
	}
	nowFn := uc.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}

	userEnvVars := domain.FilterUserEnvVars(envVars)
	rev := domain.Revision{
		RevisionID:         revID,
		Name:               name,
		SHA256:             domain.ComputeSHA256(normalized),
		RawYAML:            normalized,
		RequiredComponents: components,
		ReferencedEnvVars:  userEnvVars,
		Source:             domain.RevisionSourceRawYAML,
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
		return CreateRevisionResult{}, err
	}
	if len(stored.ReferencedEnvVars) == 0 && len(userEnvVars) > 0 {
		stored.ReferencedEnvVars = append([]string(nil), userEnvVars...)
	}
	return CreateRevisionResult{Revision: stored, Deduplicated: deduplicated}, nil
}

func runInspectionPipeline(
	guard port.SecretGuard,
	pathGuard port.PathGuard,
	extractor port.ComponentExtractor,
	rawYAML string,
) (normalized string, envVars []string, components []domain.ComponentRef, err error) {
	normalized = domain.NormalizeYAML(rawYAML)
	envVars, err = guard.Check(normalized)
	if err != nil {
		return "", nil, nil, err
	}
	if pathGuard != nil {
		if err = pathGuard.Check(normalized); err != nil {
			return "", nil, nil, err
		}
	}
	components, err = extractor.Extract(normalized)
	if err != nil {
		if !errors.Is(err, domain.ErrInvalidConfig) && !errors.Is(err, domain.ErrInvalidRequest) {
			return "", nil, nil, fmt.Errorf("%w: %v", domain.ErrInvalidConfig, err)
		}
		return "", nil, nil, err
	}
	return normalized, envVars, domain.CanonicalizeComponents(components), nil
}
