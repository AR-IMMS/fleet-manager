// Package port defines outbound application boundaries for configuration management.
package port

import (
	"context"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
)

// SecretGuard validates that OTel YAML contains no plaintext secret literals and
// only permitted ${env:VAR} confmap references, returning referenced variable names.
type SecretGuard interface {
	Check(normalizedYAML string) (envVarNames []string, err error)
}

// ComponentExtractor parses normalized OTel YAML pipelines/extensions into
// canonical required ComponentRef items.
type ComponentExtractor interface {
	Extract(normalizedYAML string) ([]domain.ComponentRef, error)
}

// ValidationResult captures native otelcol validation pass/fail diagnostics.
type ValidationResult struct {
	Valid       bool
	Diagnostics []string
}

// ConfigValidator runs offline native OpenTelemetry Collector schema/pipeline validation.
type ConfigValidator interface {
	Validate(ctx context.Context, normalizedYAML string, envVarNames []string) (ValidationResult, error)
}

// RevisionListQuery controls cursor-based listing of immutable revisions.
type RevisionListQuery struct {
	Cursor string
	Limit  int
	Source domain.RevisionSource
}

// RevisionPage holds a page of revision summaries and the next opaque cursor.
type RevisionPage struct {
	Items      []domain.Revision
	NextCursor string
}

// RevisionStore persists and queries immutable configuration revisions.
type RevisionStore interface {
	CreateOrGetBySHA256(ctx context.Context, rev domain.Revision) (stored domain.Revision, deduplicated bool, err error)
	GetByID(ctx context.Context, revisionID string) (domain.Revision, error)
	List(ctx context.Context, query RevisionListQuery) (RevisionPage, error)
}
