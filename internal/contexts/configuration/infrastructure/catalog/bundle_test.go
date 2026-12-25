package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/infrastructure/yamlparse"
)

func TestInstantiateBundleHappyPathsAndDeterminism(t *testing.T) {
	repo, err := NewEmbeddedRepository()
	if err != nil {
		t.Fatalf("NewEmbeddedRepository failed: %v", err)
	}
	compiler, err := NewCompiler(repo)
	if err != nil {
		t.Fatalf("NewCompiler failed: %v", err)
	}
	guard := yamlparse.NewSecretGuard()
	pathGuard := yamlparse.NewPathGuard()
	extractor := yamlparse.NewExtractor()

	t.Run("redis metrics plus logs merges shared egress and pipelines", func(t *testing.T) {
		items := []port.TemplateBundleItem{
			{TemplateID: "redis-metrics-otlp", ParamsJSON: `{"redis_endpoint":"127.0.0.1:6379"}`},
			{TemplateID: "redis-logs-otlp", ParamsJSON: `{}`},
		}
		bundle, err := repo.InstantiateBundle(context.Background(), items)
		if err != nil {
			t.Fatalf("InstantiateBundle failed: %v", err)
		}
		compiled, err := compiler.Compile(context.Background(), bundle.DraftJSON)
		if err != nil {
			t.Fatalf("Compile bundled draft failed: %v", err)
		}
		envVars, err := guard.Check(compiled)
		if err != nil {
			t.Fatalf("SecretGuard failed: %v", err)
		}
		if err := pathGuard.Check(compiled); err != nil {
			t.Fatalf("PathGuard failed: %v", err)
		}
		userVars := domain.FilterUserEnvVars(envVars)
		if !slices.Equal(userVars, []string{"REDIS_PASSWORD"}) {
			t.Fatalf("expected user env vars [REDIS_PASSWORD], got %v (raw=%v)", userVars, envVars)
		}

		var doc domain.ComposerDocument
		if err := json.Unmarshal([]byte(bundle.DraftJSON), &doc); err != nil {
			t.Fatalf("decode bundled draft failed: %v", err)
		}
		if len(doc.Exporters) != 1 || len(doc.Processors) != 3 || len(doc.Pipelines) != 2 {
			t.Fatalf("unexpected merged counts: exporters=%d processors=%d pipelines=%d", len(doc.Exporters), len(doc.Processors), len(doc.Pipelines))
		}
		if !strings.Contains(compiled, "metrics/redis-metrics-otlp:") || !strings.Contains(compiled, "logs/redis-logs-otlp:") {
			t.Fatalf("expected per-template pipeline names in compiled YAML:\n%s", compiled)
		}

		// Order independence across input items
		reversed, err := repo.InstantiateBundle(context.Background(), []port.TemplateBundleItem{items[1], items[0]})
		if err != nil {
			t.Fatalf("InstantiateBundle reversed failed: %v", err)
		}
		compiledRev, err := compiler.Compile(context.Background(), reversed.DraftJSON)
		if err != nil {
			t.Fatalf("Compile reversed failed: %v", err)
		}
		if compiled != compiledRev || bundle.DraftJSON != reversed.DraftJSON {
			t.Fatalf("expected deterministic bundle output regardless of input order")
		}
		if _, err := extractor.Extract(compiled); err != nil {
			t.Fatalf("Extractor failed: %v", err)
		}
	})

	t.Run("host metrics plus linux logs merges without conflict", func(t *testing.T) {
		bundle, err := repo.InstantiateBundle(context.Background(), []port.TemplateBundleItem{
			{TemplateID: "host-metrics-otlp", ParamsJSON: `{}`},
			{TemplateID: "host-logs-linux-otlp", ParamsJSON: `{}`},
		})
		if err != nil {
			t.Fatalf("expected host bundle merge to succeed, got %v", err)
		}
		compiled, err := compiler.Compile(context.Background(), bundle.DraftJSON)
		if err != nil {
			t.Fatalf("Compile host bundle failed: %v", err)
		}
		if err := pathGuard.Check(compiled); err != nil {
			t.Fatalf("PathGuard failed: %v", err)
		}
	})

	t.Run("application otlp traces plus logs dedupes identical otlp receiver", func(t *testing.T) {
		bundle, err := repo.InstantiateBundle(context.Background(), []port.TemplateBundleItem{
			{TemplateID: "app-otlp-traces", ParamsJSON: `{}`},
			{TemplateID: "app-otlp-logs", ParamsJSON: `{}`},
		})
		if err != nil {
			t.Fatalf("InstantiateBundle app otlp failed: %v", err)
		}
		var doc domain.ComposerDocument
		if err := json.Unmarshal([]byte(bundle.DraftJSON), &doc); err != nil {
			t.Fatalf("decode app otlp draft failed: %v", err)
		}
		if len(doc.Receivers) != 1 || doc.Receivers[0].ID() != "otlp" {
			t.Fatalf("expected single shared otlp receiver, got %+v", doc.Receivers)
		}
		compiled, err := compiler.Compile(context.Background(), bundle.DraftJSON)
		if err != nil {
			t.Fatalf("Compile app otlp failed: %v", err)
		}
		if !strings.Contains(compiled, "traces/app-otlp-traces:") || !strings.Contains(compiled, "logs/app-otlp-logs:") {
			t.Fatalf("expected app otlp pipelines, got:\n%s", compiled)
		}
	})

	t.Run("conflicting filelog receivers are renamed per template", func(t *testing.T) {
		bundle, err := repo.InstantiateBundle(context.Background(), []port.TemplateBundleItem{
			{TemplateID: "redis-logs-otlp", ParamsJSON: `{}`},
			{TemplateID: "postgres-logs-otlp", ParamsJSON: `{}`},
		})
		if err != nil {
			t.Fatalf("InstantiateBundle multi-filelog failed: %v", err)
		}
		var doc domain.ComposerDocument
		if err := json.Unmarshal([]byte(bundle.DraftJSON), &doc); err != nil {
			t.Fatalf("decode multi-filelog draft failed: %v", err)
		}
		if len(doc.Receivers) != 2 {
			t.Fatalf("expected 2 renamed filelog receivers, got %+v", doc.Receivers)
		}
		gotIDs := []string{doc.Receivers[0].ID(), doc.Receivers[1].ID()}
		if !slices.Equal(gotIDs, []string{"file_log/postgres-logs-otlp", "file_log/redis-logs-otlp"}) {
			t.Fatalf("unexpected renamed receiver IDs: %v", gotIDs)
		}
		compiled, err := compiler.Compile(context.Background(), bundle.DraftJSON)
		if err != nil {
			t.Fatalf("Compile multi-filelog failed: %v", err)
		}
		if err := pathGuard.Check(compiled); err != nil {
			t.Fatalf("PathGuard failed: %v", err)
		}
	})

	t.Run("mongodb metrics plus logs merges shared egress and pipelines", func(t *testing.T) {
		items := []port.TemplateBundleItem{
			{TemplateID: "mongodb-metrics-otlp", ParamsJSON: `{"mongodb_endpoint":"127.0.0.1:27017"}`},
			{TemplateID: "mongodb-logs-otlp", ParamsJSON: `{}`},
		}
		bundle, err := repo.InstantiateBundle(context.Background(), items)
		if err != nil {
			t.Fatalf("InstantiateBundle failed: %v", err)
		}
		compiled, err := compiler.Compile(context.Background(), bundle.DraftJSON)
		if err != nil {
			t.Fatalf("Compile bundled draft failed: %v", err)
		}
		envVars, err := guard.Check(compiled)
		if err != nil {
			t.Fatalf("SecretGuard failed: %v", err)
		}
		if err := pathGuard.Check(compiled); err != nil {
			t.Fatalf("PathGuard failed: %v", err)
		}
		userVars := domain.FilterUserEnvVars(envVars)
		if !slices.Equal(userVars, []string{"MONGODB_PASSWORD"}) {
			t.Fatalf("expected user env vars [MONGODB_PASSWORD], got %v (raw=%v)", userVars, envVars)
		}
		if !strings.Contains(compiled, "metrics/mongodb-metrics-otlp:") || !strings.Contains(compiled, "logs/mongodb-logs-otlp:") {
			t.Fatalf("expected per-template pipeline names in compiled YAML:\n%s", compiled)
		}

		// Order independence across input items
		reversed, err := repo.InstantiateBundle(context.Background(), []port.TemplateBundleItem{items[1], items[0]})
		if err != nil {
			t.Fatalf("InstantiateBundle reversed failed: %v", err)
		}
		compiledRev, err := compiler.Compile(context.Background(), reversed.DraftJSON)
		if err != nil {
			t.Fatalf("Compile reversed failed: %v", err)
		}
		if compiled != compiledRev || bundle.DraftJSON != reversed.DraftJSON {
			t.Fatalf("expected deterministic bundle output regardless of input order")
		}
		if _, err := extractor.Extract(compiled); err != nil {
			t.Fatalf("Extractor failed: %v", err)
		}
	})
}

func TestInstantiateBundleValidationAndConflicts(t *testing.T) {
	repo, err := NewEmbeddedRepository()
	if err != nil {
		t.Fatalf("NewEmbeddedRepository failed: %v", err)
	}

	if _, err := repo.InstantiateBundle(context.Background(), nil); !errors.Is(err, domain.ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for empty bundle, got %v", err)
	}

	if _, err := repo.InstantiateBundle(context.Background(), []port.TemplateBundleItem{
		{TemplateID: "redis-metrics-otlp"},
		{TemplateID: "redis-metrics-otlp"},
	}); !errors.Is(err, domain.ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for duplicate template_id, got %v", err)
	}

	tooMany := make([]port.TemplateBundleItem, 11)
	for i := range tooMany {
		tooMany[i] = port.TemplateBundleItem{TemplateID: "tpl"}
	}
	if _, err := repo.InstantiateBundle(context.Background(), tooMany); !errors.Is(err, domain.ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for >10 items, got %v", err)
	}

	// Conflicting shared processor (local-otlp-traces-logs uses 192 MiB vs redis-metrics-otlp 256 MiB).
	if _, err := repo.InstantiateBundle(context.Background(), []port.TemplateBundleItem{
		{TemplateID: "redis-metrics-otlp"},
		{TemplateID: "local-otlp-traces-logs"},
	}); !errors.Is(err, domain.ErrTemplateBundleConflict) {
		t.Fatalf("expected ErrTemplateBundleConflict, got %v", err)
	}
}
