package usecase

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
	"github.com/AR-IMMS/fleet-manager/internal/shared/brancherr"
)

type stubCatalogRepo struct {
	version string
	items   []domain.CatalogComponent
}

func (s stubCatalogRepo) Version() string { return s.version }

func (s stubCatalogRepo) ListComponents(_ context.Context, kind string) ([]domain.CatalogComponent, error) {
	if kind == "" {
		return s.items, nil
	}
	var out []domain.CatalogComponent
	for _, item := range s.items {
		if item.Kind == kind {
			out = append(out, item)
		}
	}
	return out, nil
}

func (s stubCatalogRepo) LookupComponent(_ context.Context, kind, typ string) (domain.CatalogComponent, bool) {
	for _, item := range s.items {
		if item.Kind == kind && item.Type == typ {
			return item, true
		}
	}
	return domain.CatalogComponent{}, false
}

type stubTemplateRepo struct {
	templates   []domain.IntegrationTemplate
	draft       string
	lastQuery   port.TemplateListQuery
	instantiate func(templateID, paramsJSON string) (port.InstantiatedDraft, error)
}

func (s *stubTemplateRepo) ListTemplates(_ context.Context, query port.TemplateListQuery) (port.TemplatePage, error) {
	s.lastQuery = query
	return port.TemplatePage{Items: s.templates, NextCursor: "next-1"}, nil
}

func (s *stubTemplateRepo) GetTemplate(_ context.Context, templateID string) (domain.IntegrationTemplate, error) {
	for _, item := range s.templates {
		if item.TemplateID == templateID {
			return item, nil
		}
	}
	return domain.IntegrationTemplate{}, domain.ErrTemplateNotFound
}

func (s *stubTemplateRepo) Instantiate(_ context.Context, templateID string, paramsJSON string) (port.InstantiatedDraft, error) {
	if s.instantiate != nil {
		return s.instantiate(templateID, paramsJSON)
	}
	return port.InstantiatedDraft{
		DraftJSON: s.draft,
		RequiredComponents: []domain.ComponentRef{
			{Kind: domain.KindReceiver, Type: "host_metrics"},
			{Kind: domain.KindExporter, Type: "otlp_http"},
		},
	}, nil
}

func (s *stubTemplateRepo) InstantiateBundle(_ context.Context, _ []port.TemplateBundleItem) (port.InstantiatedDraft, error) {
	return port.InstantiatedDraft{
		DraftJSON: s.draft,
		RequiredComponents: []domain.ComponentRef{
			{Kind: domain.KindReceiver, Type: "redis"},
			{Kind: domain.KindExporter, Type: "otlp_http"},
		},
	}, nil
}

type stubCompiler struct {
	yaml string
	err  error
}

func (s stubCompiler) Compile(context.Context, string) (string, error) {
	return s.yaml, s.err
}

type spyGuard struct {
	envVars []string
	err     error
}

func (s spyGuard) Check(yamlText string) ([]string, error) {
	if s.err != nil {
		return nil, s.err
	}
	if strings.Contains(yamlText, "plaintext-secret") {
		return nil, domain.ErrSecretLiteralDetected("exporters.otlp_http.headers.Authorization")
	}
	return s.envVars, nil
}

type spyExtractor struct {
	refs []domain.ComponentRef
	err  error
}

func (s spyExtractor) Extract(string) ([]domain.ComponentRef, error) {
	return s.refs, s.err
}

type spyValidator struct {
	res port.ValidationResult
	err error
}

func (s spyValidator) Validate(context.Context, string, []string) (port.ValidationResult, error) {
	return s.res, s.err
}

type memRevStore struct {
	calls int
	bySHA map[string]domain.Revision
}

func newMemRevStore() *memRevStore {
	return &memRevStore{bySHA: map[string]domain.Revision{}}
}

func (m *memRevStore) CreateOrGetBySHA256(_ context.Context, rev domain.Revision) (domain.Revision, bool, error) {
	m.calls++
	if existing, ok := m.bySHA[rev.SHA256]; ok {
		return existing, true, nil
	}
	m.bySHA[rev.SHA256] = rev
	return rev, false, nil
}

func (m *memRevStore) FindBySHA256(_ context.Context, sha256 string) (domain.Revision, bool, error) {
	rev, ok := m.bySHA[sha256]
	return rev, ok, nil
}

func (m *memRevStore) GetByID(context.Context, string) (domain.Revision, error) {
	return domain.Revision{}, domain.ErrRevisionNotFound
}

func (m *memRevStore) List(context.Context, port.RevisionListQuery) (port.RevisionPage, error) {
	return port.RevisionPage{}, nil
}

func TestListCatalogComponentsUseCase(t *testing.T) {
	uc := ListCatalogComponentsUseCase{
		Catalog: stubCatalogRepo{
			version: "v0.1.0",
			items: []domain.CatalogComponent{
				{Kind: domain.KindReceiver, Type: "host_metrics"},
				{Kind: domain.KindExporter, Type: "otlp_http"},
			},
		},
	}

	ver, items, err := uc.Execute(context.Background(), "")
	if err != nil || ver != "v0.1.0" || len(items) != 2 {
		t.Fatalf("unexpected result ver=%q len=%d err=%v", ver, len(items), err)
	}

	_, filtered, err := uc.Execute(context.Background(), " receiver ")
	if err != nil || len(filtered) != 1 || filtered[0].Type != "host_metrics" {
		t.Fatalf("expected filtered host_metrics, got %+v err=%v", filtered, err)
	}

	_, _, err = uc.Execute(context.Background(), "invalid_kind")
	if !errors.Is(err, domain.ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest, got %v", err)
	}
}

func TestTemplateUseCase(t *testing.T) {
	repo := &stubTemplateRepo{
		templates: []domain.IntegrationTemplate{{TemplateID: "host-metrics-otlp", Name: "Host Metrics"}},
		draft:     `{"schema_version":"v1"}`,
	}
	uc := TemplateUseCase{
		Templates: repo,
		Compiler:  stubCompiler{yaml: "receivers:\n  host_metrics:\n"},
		Guard:     spyGuard{},
		Extractor: spyExtractor{refs: []domain.ComponentRef{{Kind: domain.KindReceiver, Type: "host_metrics"}}},
	}

	page, err := uc.List(context.Background(), port.TemplateListQuery{Limit: 999, Cursor: " c1 "})
	if err != nil || len(page.Items) != 1 || repo.lastQuery.Limit != domain.MaxListLimit || repo.lastQuery.Cursor != "c1" {
		t.Fatalf("unexpected list result: page=%+v query=%+v err=%v", page, repo.lastQuery, err)
	}

	// InheritLive triggers deferred branch error.
	_, err = uc.Instantiate(context.Background(), InstantiateTemplateRequest{
		TemplateID:  "host-metrics-otlp",
		InheritLive: true,
	})
	var be *brancherr.BranchError
	if !errors.As(err, &be) || be.Tag != "BRANCH[G03-P01-LiveTemplateInheritance]" {
		t.Fatalf("expected BRANCH[G03-P01-LiveTemplateInheritance], got %v", err)
	}

	// Plaintext secret injected via params fails SecretGuard even during preview.
	ucSecret := uc
	ucSecret.Compiler = stubCompiler{yaml: "exporters:\n  otlp_http:\n    headers:\n      Authorization: plaintext-secret\n"}
	_, err = ucSecret.Instantiate(context.Background(), InstantiateTemplateRequest{TemplateID: "host-metrics-otlp"})
	if !errors.As(err, &be) || be.Tag != "BRANCH[G02-P04-VaultKMSSecretInjection]" {
		t.Fatalf("expected secret guard error, got %v", err)
	}

	// Happy Copy-on-Create snapshot filters agent-injected env vars and preserves user env vars.
	ucWithEnv := uc
	ucWithEnv.Guard = spyGuard{envVars: []string{"AR_IMMS_OTLP_TOKEN_FILE", "OTEL_GATEWAY_ENDPOINT", "REDIS_PASSWORD"}}
	res, err := ucWithEnv.Instantiate(context.Background(), InstantiateTemplateRequest{TemplateID: "host-metrics-otlp"})
	if err != nil {
		t.Fatalf("expected instantiate success, got %v", err)
	}
	if res.DraftJSON != `{"schema_version":"v1"}` || len(res.RequiredComponents) != 1 || !slices.Equal(res.ReferencedEnvVars, []string{"REDIS_PASSWORD"}) {
		t.Fatalf("unexpected instantiate result: %+v", res)
	}

	// Bundle instantiation rejects inherit_live and preserves user env vars.
	_, err = ucWithEnv.InstantiateBundle(context.Background(), InstantiateBundleRequest{
		Items:       []port.TemplateBundleItem{{TemplateID: "redis-metrics-otlp"}},
		InheritLive: true,
	})
	if !errors.As(err, &be) || be.Tag != "BRANCH[G03-P01-LiveTemplateInheritance]" {
		t.Fatalf("expected BRANCH[G03-P01-LiveTemplateInheritance] on bundle, got %v", err)
	}
	bundleRes, err := ucWithEnv.InstantiateBundle(context.Background(), InstantiateBundleRequest{
		Items: []port.TemplateBundleItem{{TemplateID: "redis-metrics-otlp"}},
	})
	if err != nil || !slices.Equal(bundleRes.ReferencedEnvVars, []string{"REDIS_PASSWORD"}) {
		t.Fatalf("unexpected bundle result: %+v err=%v", bundleRes, err)
	}
}

func TestComposeRevisionUseCase(t *testing.T) {
	fixedTime := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	store := newMemRevStore()
	compiledYAML := "receivers:\n  host_metrics:\nexporters:\n  otlp_http:\n    endpoint: ${env:OTLP_HTTP_ENDPOINT}\nservice:\n  pipelines:\n    metrics:\n      receivers:\n        - host_metrics\n      exporters:\n        - otlp_http\n"

	uc := ComposeRevisionUseCase{
		Compiler:  stubCompiler{yaml: compiledYAML},
		Guard:     spyGuard{envVars: []string{"AR_IMMS_OTLP_CA_FILE", "OTLP_HTTP_ENDPOINT", "OTEL_GATEWAY_ENDPOINT"}},
		Extractor: spyExtractor{refs: []domain.ComponentRef{{Kind: domain.KindExporter, Type: "otlp_http"}, {Kind: domain.KindReceiver, Type: "host_metrics"}}},
		Validator: spyValidator{res: port.ValidationResult{Valid: false, Diagnostics: []string{"bad pipeline"}}},
		Store:     store,
		Now:       func() time.Time { return fixedTime },
	}

	// dry_run=true without ActorID must succeed in returning diagnostics without touching Store.
	dryFail, err := uc.Execute(context.Background(), ComposeRevisionRequest{
		ComposerJSON: `{"schema_version":"v1"}`,
		DryRun:       true,
	})
	if err != nil {
		t.Fatalf("expected dry_run validation failure as report, got error %v", err)
	}
	if dryFail.Valid || dryFail.Revision != nil || store.calls != 0 || len(dryFail.Diagnostics) != 1 || !slices.Equal(dryFail.ReferencedEnvVars, []string{"OTLP_HTTP_ENDPOINT"}) {
		t.Fatalf("unexpected dryFail result: %+v calls=%d", dryFail, store.calls)
	}

	// dry_run=false requires ActorID.
	_, err = uc.Execute(context.Background(), ComposeRevisionRequest{
		ComposerJSON: `{"schema_version":"v1"}`,
		DryRun:       false,
	})
	if !errors.Is(err, domain.ErrInvalidRequest) {
		t.Fatalf("expected actor required error, got %v", err)
	}

	// dry_run=false with invalid validator returns *ValidationError and does not persist.
	_, err = uc.Execute(context.Background(), ComposeRevisionRequest{
		ComposerJSON: `{"schema_version":"v1"}`,
		DryRun:       false,
		ActorID:      "operator-1",
	})
	var valErr *ValidationError
	if !errors.As(err, &valErr) || store.calls != 0 {
		t.Fatalf("expected ValidationError without store writes, got err=%v calls=%d", err, store.calls)
	}

	// dry_run=true with invalid name is rejected before compiling.
	if _, err := uc.Execute(context.Background(), ComposeRevisionRequest{
		ComposerJSON: `{"schema_version":"v1"}`,
		DryRun:       true,
		Name:         "   ",
	}); !errors.Is(err, domain.ErrInvalidRequest) {
		t.Fatalf("expected invalid name error on dry_run, got %v", err)
	}

	// dry_run=false valid -> persists REVISION_SOURCE_COMPOSER and deduplicates on repeat.
	uc.Validator = spyValidator{res: port.ValidationResult{Valid: true}}
	first, err := uc.Execute(context.Background(), ComposeRevisionRequest{
		ComposerJSON: `{"schema_version":"v1"}`,
		DryRun:       false,
		Name:         "  host-metrics-v1  ",
		Description:  "  Host metrics draft  ",
		ActorID:      "operator-1",
	})
	if err != nil {
		t.Fatalf("expected first persist success, got %v", err)
	}
	if !first.Valid || first.Deduplicated || first.Revision == nil || first.Revision.Source != domain.RevisionSourceComposer || first.Revision.Name != "host-metrics-v1" || first.Revision.Description != "Host metrics draft" {
		t.Fatalf("unexpected first result: %+v", first)
	}

	second, err := uc.Execute(context.Background(), ComposeRevisionRequest{
		ComposerJSON: `{"schema_version":"v1"}`,
		DryRun:       false,
		Name:         "other-name",
		ActorID:      "operator-2",
	})
	if err != nil || !second.Deduplicated || second.Revision.RevisionID != first.Revision.RevisionID || second.Revision.Name != "host-metrics-v1" {
		t.Fatalf("expected SHA-256 deduplication preserving name, got second=%+v err=%v", second, err)
	}
}
