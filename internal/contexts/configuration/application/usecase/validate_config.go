package usecase

import (
	"context"
	"fmt"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
)

// ValidateConfigReport captures the dry-run validation outcome without persisting state.
type ValidateConfigReport struct {
	Valid              bool
	RequiredComponents []domain.ComponentRef
	ReferencedEnvVars  []string
	Diagnostics        []string
}

// ValidateConfigUseCase performs Secret Guard + Component Extraction + Native OTel validation.
type ValidateConfigUseCase struct {
	Guard        port.SecretGuard
	PathGuard    port.PathGuard
	Extractor    port.ComponentExtractor
	Validator    port.ConfigValidator
	MaxYAMLBytes int
}

// Execute validates raw OTel YAML offline without touching persistence.
func (uc ValidateConfigUseCase) Execute(ctx context.Context, rawYAML string) (ValidateConfigReport, error) {
	if ctx == nil {
		return ValidateConfigReport{}, fmt.Errorf("%w: context is required", domain.ErrInvalidRequest)
	}
	if uc.Guard == nil || uc.Extractor == nil || uc.Validator == nil {
		return ValidateConfigReport{}, fmt.Errorf("%w: validator dependencies are incomplete", domain.ErrValidatorUnavailable)
	}
	if err := domain.ValidateRawYAMLInput(rawYAML, uc.MaxYAMLBytes); err != nil {
		return ValidateConfigReport{}, err
	}

	normalized, envVars, components, err := runInspectionPipeline(uc.Guard, uc.PathGuard, uc.Extractor, rawYAML)
	if err != nil {
		return ValidateConfigReport{}, err
	}
	userEnvVars := domain.FilterUserEnvVars(envVars)
	valRes, err := uc.Validator.Validate(ctx, normalized, envVars)
	if err != nil {
		return ValidateConfigReport{}, err
	}
	if !valRes.Valid {
		return ValidateConfigReport{
			Valid:              false,
			RequiredComponents: components,
			ReferencedEnvVars:  userEnvVars,
			Diagnostics:        valRes.Diagnostics,
		}, nil
	}
	return ValidateConfigReport{
		Valid:              true,
		RequiredComponents: components,
		ReferencedEnvVars:  userEnvVars,
		Diagnostics:        valRes.Diagnostics,
	}, nil
}
