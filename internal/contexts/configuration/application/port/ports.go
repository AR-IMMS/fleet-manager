// Package port defines outbound application boundaries for configuration management.
package port

import (
	"context"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
)

// SecretGuard validates that OTel YAML contains no plaintext secret literals and
// only permitted ${env:VAR} confmap references, returning referenced variable names.
type SecretGuard interface {
	Check(normalizedYAML string) (envVarNames []string, err error)
}

// PathGuard validates that filelog receivers and file_storage extensions do not
// reference sensitive host paths, path traversal, or directories outside allowed roots.
type PathGuard interface {
	Check(normalizedYAML string) error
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
	FindBySHA256(ctx context.Context, sha256 string) (domain.Revision, bool, error)
	GetByID(ctx context.Context, revisionID string) (domain.Revision, error)
	List(ctx context.Context, query RevisionListQuery) (RevisionPage, error)
}

// ConfigurationListQuery controls cursor-based listing of 2-tier configurations.
type ConfigurationListQuery struct {
	Cursor   string
	Limit    int
	Platform string
	Source   domain.RevisionSource
	Search   string
}

// ConfigurationPage holds a page of Configuration summaries and the next opaque cursor.
type ConfigurationPage struct {
	Items      []domain.Configuration
	NextCursor string
}

// ConfigurationRevisionListQuery controls version DESC pagination within one Configuration.
type ConfigurationRevisionListQuery struct {
	ConfigID string
	Cursor   string
	Limit    int
}

// ConfigurationUpdatePatch captures metadata-only updates to a Configuration.
type ConfigurationUpdatePatch struct {
	HasName          bool
	Name             string
	NameNormalized   string
	HasDescription   bool
	Description      string
	ClearDescription bool
	UpdatedAt        time.Time
}

// ConfigurationStore manages atomic 2-tier Configuration + Revision persistence.
type ConfigurationStore interface {
	CreateWithInitialRevision(ctx context.Context, cfg domain.Configuration, rev domain.Revision) (domain.Configuration, domain.Revision, error)
	GetByID(ctx context.Context, configID string) (domain.Configuration, error)
	List(ctx context.Context, query ConfigurationListQuery) (ConfigurationPage, error)
	UpdateMetadata(ctx context.Context, configID string, patch ConfigurationUpdatePatch) (domain.Configuration, error)
	AppendRevisionIfChanged(ctx context.Context, configID string, rev domain.Revision) (stored domain.Revision, deduplicated bool, err error)
	ListRevisionsByConfig(ctx context.Context, query ConfigurationRevisionListQuery) (RevisionPage, error)
}

// CatalogRepository provides read-only access to the curated ar-imms-otelcol component catalog.
type CatalogRepository interface {
	Version() string
	ListComponents(ctx context.Context, kind string) ([]domain.CatalogComponent, error)
	LookupComponent(ctx context.Context, kind, typ string) (domain.CatalogComponent, bool)
}

// TemplateListQuery controls cursor-based listing of starter integration templates.
type TemplateListQuery struct {
	Cursor string
	Limit  int
}

// TemplatePage holds a page of Copy-on-Create templates and the next opaque cursor.
type TemplatePage struct {
	Items      []domain.IntegrationTemplate
	NextCursor string
}

// InstantiatedDraft holds a Copy-on-Create Composer JSON snapshot ready for editing/compilation.
type InstantiatedDraft struct {
	DraftJSON          string
	RequiredComponents []domain.ComponentRef
}

// TemplateBundleItem selects one starter integration template and its parameter overrides.
type TemplateBundleItem struct {
	TemplateID string
	ParamsJSON string
}

// TemplateRepository provides read-only starter templates and Copy-on-Create instantiation.
type TemplateRepository interface {
	ListTemplates(ctx context.Context, query TemplateListQuery) (TemplatePage, error)
	GetTemplate(ctx context.Context, templateID string) (domain.IntegrationTemplate, error)
	Instantiate(ctx context.Context, templateID string, paramsJSON string) (InstantiatedDraft, error)
	InstantiateBundle(ctx context.Context, items []TemplateBundleItem) (InstantiatedDraft, error)
}

// ComposerCompiler performs 1-way deterministic compilation from Composer JSON v1 into LF OTel YAML.
type ComposerCompiler interface {
	Compile(ctx context.Context, composerJSON string) (normalizedYAML string, err error)
}
