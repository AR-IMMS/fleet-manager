package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
)

type memConfigStore struct {
	configs map[string]domain.Configuration
	names   map[string]string
	revs    map[string]domain.Revision
	byCfg   map[string][]string
}

func newMemConfigStore() *memConfigStore {
	return &memConfigStore{
		configs: map[string]domain.Configuration{},
		names:   map[string]string{},
		revs:    map[string]domain.Revision{},
		byCfg:   map[string][]string{},
	}
}

func (m *memConfigStore) CreateWithInitialRevision(_ context.Context, cfg domain.Configuration, rev domain.Revision) (domain.Configuration, domain.Revision, error) {
	if _, dup := m.names[cfg.NameNormalized]; dup {
		return domain.Configuration{}, domain.Revision{}, domain.ErrConfigurationNameConflict
	}
	m.names[cfg.NameNormalized] = cfg.ConfigID
	m.configs[cfg.ConfigID] = cfg.Clone()
	m.revs[rev.RevisionID] = rev.Clone()
	m.byCfg[cfg.ConfigID] = []string{rev.RevisionID}
	return cfg.Clone(), rev.Clone(), nil
}

func (m *memConfigStore) GetByID(_ context.Context, configID string) (domain.Configuration, error) {
	c, ok := m.configs[configID]
	if !ok {
		return domain.Configuration{}, domain.ErrConfigurationNotFound
	}
	return c.Clone(), nil
}

func (m *memConfigStore) List(_ context.Context, query port.ConfigurationListQuery) (port.ConfigurationPage, error) {
	items := make([]domain.Configuration, 0, len(m.configs))
	for _, c := range m.configs {
		if query.Platform != "" && c.Platform != query.Platform {
			continue
		}
		if query.Source != "" && c.LatestSource != query.Source {
			continue
		}
		items = append(items, c.Clone())
	}
	return port.ConfigurationPage{Items: items}, nil
}

func (m *memConfigStore) UpdateMetadata(_ context.Context, configID string, patch port.ConfigurationUpdatePatch) (domain.Configuration, error) {
	c, ok := m.configs[configID]
	if !ok {
		return domain.Configuration{}, domain.ErrConfigurationNotFound
	}
	if patch.HasName {
		if owner, dup := m.names[patch.NameNormalized]; dup && owner != configID {
			return domain.Configuration{}, domain.ErrConfigurationNameConflict
		}
		delete(m.names, c.NameNormalized)
		c.Name = patch.Name
		c.NameNormalized = patch.NameNormalized
		m.names[c.NameNormalized] = configID
	}
	if patch.ClearDescription {
		c.Description = ""
	} else if patch.HasDescription {
		c.Description = patch.Description
	}
	c.UpdatedAt = patch.UpdatedAt
	m.configs[configID] = c
	return c.Clone(), nil
}

func (m *memConfigStore) AppendRevisionIfChanged(_ context.Context, configID string, rev domain.Revision) (domain.Revision, bool, error) {
	c, ok := m.configs[configID]
	if !ok {
		return domain.Revision{}, false, domain.ErrConfigurationNotFound
	}
	if rev.SHA256 == c.LatestRevisionSHA256 {
		return m.revs[c.LatestRevisionID].Clone(), true, nil
	}
	c.LatestVersion++
	rev.Version = c.LatestVersion
	rev.ConfigID = configID
	c.LatestRevisionID = rev.RevisionID
	c.LatestRevisionSHA256 = rev.SHA256
	c.LatestSource = rev.Source
	c.LatestRequiredComponents = rev.RequiredComponents
	c.UpdatedAt = rev.CreatedAt
	m.configs[configID] = c
	m.revs[rev.RevisionID] = rev.Clone()
	m.byCfg[configID] = append([]string{rev.RevisionID}, m.byCfg[configID]...)
	return rev.Clone(), false, nil
}

func (m *memConfigStore) ListRevisionsByConfig(_ context.Context, query port.ConfigurationRevisionListQuery) (port.RevisionPage, error) {
	ids := m.byCfg[query.ConfigID]
	items := make([]domain.Revision, 0, len(ids))
	for _, id := range ids {
		items = append(items, m.revs[id].Clone())
	}
	return port.RevisionPage{Items: items}, nil
}

type stubCatalog struct {
	items map[domain.ComponentRef]domain.CatalogComponent
}

func (s stubCatalog) Version() string { return "v0.2.0" }
func (s stubCatalog) ListComponents(_ context.Context, _ string) ([]domain.CatalogComponent, error) {
	return nil, nil
}
func (s stubCatalog) LookupComponent(_ context.Context, kind, typ string) (domain.CatalogComponent, bool) {
	c, ok := s.items[domain.ComponentRef{Kind: kind, Type: typ}]
	return c, ok
}

func TestConfigurationUseCasePlatformCrossValidationAndRevert(t *testing.T) {
	ctx := context.Background()
	cfgStore := newMemConfigStore()
	extractor := &stubExtractor{items: []domain.ComponentRef{{Kind: domain.KindReceiver, Type: "journald"}}}
	cat := stubCatalog{items: map[domain.ComponentRef]domain.CatalogComponent{
		{Kind: domain.KindReceiver, Type: "journald"}:     {Kind: domain.KindReceiver, Type: "journald", Platforms: []string{"linux"}},
		{Kind: domain.KindReceiver, Type: "host_metrics"}: {Kind: domain.KindReceiver, Type: "host_metrics"},
	}}
	uc := ConfigurationUseCase{
		ConfigStore: cfgStore,
		Catalog:     cat,
		Guard:       &stubGuard{},
		Extractor:   extractor,
		Validator:   &stubValidator{res: port.ValidationResult{Valid: true}},
		Now:         func() time.Time { return time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC) },
	}

	// Windows config with Linux-only journald must fail with ErrPlatformComponentIncompatible.
	if _, err := uc.Create(ctx, CreateConfigurationRequest{
		Name: "win-bad", Platform: "windows", RawYAML: "receivers:\n  journald: {}\n", ActorID: "admin",
	}); !errors.Is(err, domain.ErrPlatformComponentIncompatible) {
		t.Fatalf("expected ErrPlatformComponentIncompatible, got %v", err)
	}

	// Both raw_yaml and composer_json must fail XOR validation.
	if _, err := uc.Create(ctx, CreateConfigurationRequest{
		Name: "both", Platform: "linux", RawYAML: "a: 1", ComposerJSON: "{}", ActorID: "admin",
	}); !errors.Is(err, domain.ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for XOR violation, got %v", err)
	}

	// Create Linux config v1.
	created, err := uc.Create(ctx, CreateConfigurationRequest{
		Name: "Linux-Prod", Description: "Initial", Platform: "linux", ChangeNote: "v1 note",
		RawYAML: "receivers:\n  journald: {}\n", ActorID: "admin",
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if created.LatestRevision.Version != 1 || created.Configuration.LatestVersion != 1 {
		t.Fatalf("expected v1, got cfg=%d rev=%d", created.Configuration.LatestVersion, created.LatestRevision.Version)
	}

	// Case-insensitive duplicate name must conflict.
	if _, err := uc.Create(ctx, CreateConfigurationRequest{
		Name: "linux-prod", Platform: "linux", RawYAML: "receivers:\n  journald: {}\n", ActorID: "admin",
	}); !errors.Is(err, domain.ErrConfigurationNameConflict) {
		t.Fatalf("expected ErrConfigurationNameConflict, got %v", err)
	}

	// PATCH with no fields fails.
	if _, err := uc.Update(ctx, UpdateConfigurationRequest{ConfigID: created.Configuration.ConfigID, ActorID: "admin"}); !errors.Is(err, domain.ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for empty update, got %v", err)
	}

	// Save v2.
	v2, err := uc.CreateRevision(ctx, CreateConfigurationRevisionRequest{
		ConfigID: created.Configuration.ConfigID, RawYAML: "receivers:\n  host_metrics: {}\n", ChangeNote: "v2", ActorID: "admin",
	})
	if err != nil || v2.Deduplicated || v2.Revision.Version != 2 {
		t.Fatalf("expected v2 created, got %+v err=%v", v2, err)
	}

	// Repeat v2 -> deduplicated true.
	v2dup, err := uc.CreateRevision(ctx, CreateConfigurationRevisionRequest{
		ConfigID: created.Configuration.ConfigID, RawYAML: "receivers:\n  host_metrics: {}\n", ChangeNote: "dup", ActorID: "admin",
	})
	if err != nil || !v2dup.Deduplicated || v2dup.Revision.Version != 2 {
		t.Fatalf("expected v2 deduplicated, got %+v err=%v", v2dup, err)
	}

	// Revert v2 back to v1 YAML -> creates v3 (deduplicated false).
	v3, err := uc.CreateRevision(ctx, CreateConfigurationRevisionRequest{
		ConfigID: created.Configuration.ConfigID, RawYAML: "receivers:\n  journald: {}\n", ChangeNote: "revert to v1", ActorID: "admin",
	})
	if err != nil || v3.Deduplicated || v3.Revision.Version != 3 {
		t.Fatalf("expected v3 created on revert, got %+v err=%v", v3, err)
	}
}
