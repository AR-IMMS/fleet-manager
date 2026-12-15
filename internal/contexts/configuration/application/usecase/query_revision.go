package usecase

import (
	"context"
	"fmt"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
)

// QueryRevisionUseCase serves immutable read/list operations for configuration revisions.
type QueryRevisionUseCase struct {
	Store port.RevisionStore
	Guard port.SecretGuard
}

// Get fetches one revision by canonical lowercase UUID.
func (uc QueryRevisionUseCase) Get(ctx context.Context, revisionID string) (domain.Revision, error) {
	if ctx == nil {
		return domain.Revision{}, fmt.Errorf("%w: context is required", domain.ErrInvalidRequest)
	}
	if uc.Store == nil {
		return domain.Revision{}, fmt.Errorf("%w: revision store is not configured", domain.ErrStoreUnavailable)
	}
	if !domain.IsValidUUID(revisionID) {
		return domain.Revision{}, fmt.Errorf("%w: revision_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	rev, err := uc.Store.GetByID(ctx, revisionID)
	if err != nil {
		return domain.Revision{}, err
	}
	if uc.Guard != nil && rev.RawYAML != "" {
		if envVars, checkErr := uc.Guard.Check(rev.RawYAML); checkErr == nil {
			rev.ReferencedEnvVars = domain.FilterUserEnvVars(envVars)
		}
	}
	return rev, nil
}

// List returns descending cursor-paginated revision summaries.
func (uc QueryRevisionUseCase) List(ctx context.Context, query port.RevisionListQuery) (port.RevisionPage, error) {
	if ctx == nil {
		return port.RevisionPage{}, fmt.Errorf("%w: context is required", domain.ErrInvalidRequest)
	}
	if uc.Store == nil {
		return port.RevisionPage{}, fmt.Errorf("%w: revision store is not configured", domain.ErrStoreUnavailable)
	}
	if query.Limit == 0 {
		query.Limit = domain.DefaultListLimit
	}
	if query.Limit < 1 || query.Limit > domain.MaxListLimit {
		return port.RevisionPage{}, fmt.Errorf("%w: limit must be between 1 and %d", domain.ErrInvalidRequest, domain.MaxListLimit)
	}
	if query.Source != "" && query.Source != domain.RevisionSourceRawYAML && query.Source != domain.RevisionSourceComposer {
		return port.RevisionPage{}, fmt.Errorf("%w: unsupported revision source filter", domain.ErrInvalidRequest)
	}
	return uc.Store.List(ctx, query)
}
