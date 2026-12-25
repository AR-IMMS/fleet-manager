package catalog

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/infrastructure/validator"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/infrastructure/yamlparse"
	"github.com/AR-IMMS/fleet-manager/internal/shared/brancherr"
	"gopkg.in/yaml.v3"
)

func TestEmbeddedRepositoryParityAndCopyOnCreate(t *testing.T) {
	repo, err := NewEmbeddedRepository()
	if err != nil {
		t.Fatalf("NewEmbeddedRepository failed: %v", err)
	}
	if repo.Version() != "v0.3.0" {
		t.Fatalf("expected catalog version v0.3.0, got %q", repo.Version())
	}

	components, err := repo.ListComponents(context.Background(), "")
	if err != nil {
		t.Fatalf("ListComponents failed: %v", err)
	}
	if len(components) != 26 {
		t.Fatalf("expected 26 curated components, got %d", len(components))
	}

	// Verify v0.1.0 and v0.2.0 backward compatibility remain intact alongside v0.3.0.
	repoV1, err := NewEmbeddedRepositoryForVersion("v0.1.0")
	if err != nil || repoV1.Version() != "v0.1.0" {
		t.Fatalf("NewEmbeddedRepositoryForVersion(v0.1.0) failed: repo=%+v err=%v", repoV1, err)
	}
	v1Components, err := repoV1.ListComponents(context.Background(), "")
	if err != nil || len(v1Components) != 17 {
		t.Fatalf("expected 17 v0.1.0 components, got %d err=%v", len(v1Components), err)
	}
	repoV2, err := NewEmbeddedRepositoryForVersion("v0.2.0")
	if err != nil || repoV2.Version() != "v0.2.0" {
		t.Fatalf("NewEmbeddedRepositoryForVersion(v0.2.0) failed: repo=%+v err=%v", repoV2, err)
	}
	v2Components, err := repoV2.ListComponents(context.Background(), "")
	if err != nil || len(v2Components) != 25 {
		t.Fatalf("expected 25 v0.2.0 components, got %d err=%v", len(v2Components), err)
	}

	// Verify Copy-on-Create isolation on ListComponents slices.
	components[0].Type = "mutated"
	freshComponents, err := repo.ListComponents(context.Background(), "")
	if err != nil || freshComponents[0].Type == "mutated" {
		t.Fatalf("catalog list must return independent clones")
	}

	// Verify exact parity with telemetry-agent builder-config.yaml if sibling repo exists.
	builderPath := filepath.Clean(filepath.Join("..", "..", "..", "..", "..", "..", "telemetry-agent", "packaging", "collector", "builder-config.yaml"))
	if rawBuilder, readErr := os.ReadFile(builderPath); readErr == nil {
		assertBuilderParity(t, rawBuilder, repo)
	} else {
		t.Logf("skipping sibling builder-config.yaml parity check (%v)", readErr)
	}

	// Verify all 16 templates paginate cleanly and instantiate independent drafts.
	page1, err := repo.ListTemplates(context.Background(), port.TemplateListQuery{Limit: 10})
	if err != nil || len(page1.Items) != 10 || page1.NextCursor == "" {
		t.Fatalf("unexpected page1: %+v err=%v", page1, err)
	}
	page2, err := repo.ListTemplates(context.Background(), port.TemplateListQuery{Cursor: page1.NextCursor, Limit: 10})
	if err != nil || len(page2.Items) != 6 || page2.NextCursor != "" {
		t.Fatalf("unexpected page2: %+v err=%v", page2, err)
	}

	// Verify platform metadata on OS-specific catalog components and stack metadata on templates.
	journald, ok := repo.LookupComponent(context.Background(), domain.KindReceiver, "journald")
	if !ok || !slices.Equal(journald.Platforms, []string{"linux"}) {
		t.Fatalf("expected journald platforms [linux], got %+v ok=%v", journald, ok)
	}
	winEvent, ok := repo.LookupComponent(context.Background(), domain.KindReceiver, "windows_event_log")
	if !ok || !slices.Equal(winEvent.Platforms, []string{"windows"}) {
		t.Fatalf("expected windows_event_log platforms [windows], got %+v ok=%v", winEvent, ok)
	}
	redisLogs, err := repo.GetTemplate(context.Background(), "redis-logs-otlp")
	if err != nil || redisLogs.Stack != domain.StackRedis || redisLogs.Signal != domain.SignalLogs || !slices.Equal(redisLogs.Platforms, []string{"linux"}) {
		t.Fatalf("unexpected redis-logs-otlp template metadata: %+v err=%v", redisLogs, err)
	}
	mongoReceiver, ok := repo.LookupComponent(context.Background(), domain.KindReceiver, "mongodb")
	if !ok || !slices.Equal(mongoReceiver.SupportedSignals, []string{domain.SignalMetrics}) {
		t.Fatalf("expected mongodb receiver supporting [metrics], got %+v ok=%v", mongoReceiver, ok)
	}
	mongoMetrics, err := repo.GetTemplate(context.Background(), "mongodb-metrics-otlp")
	if err != nil || mongoMetrics.Stack != domain.StackMongoDB || mongoMetrics.Signal != domain.SignalMetrics || !slices.Equal(mongoMetrics.Platforms, []string{"linux", "windows"}) {
		t.Fatalf("unexpected mongodb-metrics-otlp template metadata: %+v err=%v", mongoMetrics, err)
	}
	mongoLogs, err := repo.GetTemplate(context.Background(), "mongodb-logs-otlp")
	if err != nil || mongoLogs.Stack != domain.StackMongoDB || mongoLogs.Signal != domain.SignalLogs || !slices.Equal(mongoLogs.Platforms, []string{"linux"}) {
		t.Fatalf("unexpected mongodb-logs-otlp template metadata: %+v err=%v", mongoLogs, err)
	}

	draftA, err := repo.Instantiate(context.Background(), "host-metrics-otlp", `{"collection_interval":"15s"}`)
	if err != nil {
		t.Fatalf("instantiate 15s failed: %v", err)
	}
	draftB, err := repo.Instantiate(context.Background(), "host-metrics-otlp", `{}`)
	if err != nil {
		t.Fatalf("instantiate defaults failed: %v", err)
	}
	if !strings.Contains(draftA.DraftJSON, "15s") || !strings.Contains(draftB.DraftJSON, "30s") {
		t.Fatalf("expected independent instantiated drafts: A=%s B=%s", draftA.DraftJSON, draftB.DraftJSON)
	}
}

func assertBuilderParity(t *testing.T, rawBuilder []byte, repo *EmbeddedRepository) {
	t.Helper()
	var builder struct {
		Receivers []struct {
			GoMod string `yaml:"gomod"`
		} `yaml:"receivers"`
		Processors []struct {
			GoMod string `yaml:"gomod"`
		} `yaml:"processors"`
		Exporters []struct {
			GoMod string `yaml:"gomod"`
		} `yaml:"exporters"`
		Extensions []struct {
			GoMod string `yaml:"gomod"`
		} `yaml:"extensions"`
	}
	if err := yaml.Unmarshal(rawBuilder, &builder); err != nil {
		t.Fatalf("parse builder-config.yaml failed: %v", err)
	}
	modToCanonical := map[string]string{
		"nopreceiver":                "nop",
		"otlpreceiver":               "otlp",
		"hostmetricsreceiver":        "host_metrics",
		"dockerstatsreceiver":        "docker_stats",
		"redisreceiver":              "redis",
		"prometheusreceiver":         "prometheus",
		"postgresqlreceiver":         "postgresql",
		"mongodbreceiver":            "mongodb",
		"filelogreceiver":            "file_log",
		"journaldreceiver":           "journald",
		"windowseventlogreceiver":    "windows_event_log",
		"attributesprocessor":        "attributes",
		"batchprocessor":             "batch",
		"filterprocessor":            "filter",
		"memorylimiterprocessor":     "memory_limiter",
		"resourceprocessor":          "resource",
		"resourcedetectionprocessor": "resource_detection",
		"transformprocessor":         "transform",
		"nopexporter":                "nop",
		"otlpexporter":               "otlp_grpc",
		"otlphttpexporter":           "otlp_http",
		"debugexporter":              "debug",
		"opampextension":             "opamp",
		"healthcheckextension":       "health_check",
		"bearertokenauthextension":   "bearertokenauth",
		"filestorage":                "file_storage",
	}
	checkGroup := func(kind string, entries []struct {
		GoMod string `yaml:"gomod"`
	}) {
		var expected []string
		for _, entry := range entries {
			modPath := strings.Fields(entry.GoMod)[0]
			pkg := modPath[strings.LastIndex(modPath, "/")+1:]
			// Internal arimms_* components live in builder-config.yaml without expanding the curated catalog.
			if strings.HasPrefix(modPath, "github.com/ar-imms/telemetry-agent/collector/components") {
				continue
			}
			canonical, ok := modToCanonical[pkg]
			if !ok {
				t.Fatalf("unmapped builder module %q for kind %s", pkg, kind)
			}
			expected = append(expected, canonical)
			if _, found := repo.LookupComponent(context.Background(), kind, canonical); !found {
				t.Fatalf("catalog missing component %s/%s from builder-config.yaml", kind, canonical)
			}
		}
		listed, err := repo.ListComponents(context.Background(), kind)
		if err != nil {
			t.Fatalf("ListComponents(%s) failed: %v", kind, err)
		}
		if len(listed) != len(expected) {
			t.Fatalf("kind %s count mismatch: catalog=%d builder=%d", kind, len(listed), len(expected))
		}
	}
	checkGroup(domain.KindReceiver, builder.Receivers)
	checkGroup(domain.KindProcessor, builder.Processors)
	checkGroup(domain.KindExporter, builder.Exporters)
	checkGroup(domain.KindExtension, builder.Extensions)
}

func TestCompilerDeterminismAndBranchGuards(t *testing.T) {
	repo, err := NewEmbeddedRepository()
	if err != nil {
		t.Fatalf("NewEmbeddedRepository failed: %v", err)
	}
	compiler, err := NewCompiler(repo)
	if err != nil {
		t.Fatalf("NewCompiler failed: %v", err)
	}

	jsonOrderA := `{
		"schema_version": "v1",
		"receivers": [
			{"type": "otlp", "config": {"protocols": {"http": {"endpoint": "0.0.0.0:4318"}, "grpc": {"endpoint": "0.0.0.0:4317"}}}},
			{"type": "host_metrics", "config": {"scrapers": {"memory": {}, "cpu": {}}, "collection_interval": "30s"}}
		],
		"processors": [
			{"type": "batch", "config": {"timeout": "5s", "send_batch_size": 512}},
			{"type": "memory_limiter", "config": {"limit_mib": 256, "check_interval": "5s"}}
		],
		"exporters": [
			{"type": "otlp_http", "config": {"headers": {"X-B": "2", "X-A": "1"}, "endpoint": "${env:OTLP_HTTP_ENDPOINT}"}}
		],
		"pipelines": [
			{"signal": "metrics", "receivers": ["host_metrics", "otlp"], "processors": ["memory_limiter", "batch"], "exporters": ["otlp_http"]}
		]
	}`

	jsonOrderB := `{
		"pipelines": [
			{"signal": "metrics", "exporters": ["otlp_http"], "processors": ["memory_limiter", "batch"], "receivers": ["host_metrics", "otlp"]}
		],
		"exporters": [
			{"config": {"endpoint": "${env:OTLP_HTTP_ENDPOINT}", "headers": {"X-A": "1", "X-B": "2"}}, "type": "otlp_http"}
		],
		"processors": [
			{"config": {"check_interval": "5s", "limit_mib": 256}, "type": "memory_limiter"},
			{"config": {"send_batch_size": 512, "timeout": "5s"}, "type": "batch"}
		],
		"receivers": [
			{"config": {"collection_interval": "30s", "scrapers": {"cpu": {}, "memory": {}}}, "type": "host_metrics"},
			{"config": {"protocols": {"grpc": {"endpoint": "0.0.0.0:4317"}, "http": {"endpoint": "0.0.0.0:4318"}}}, "type": "otlp"}
		],
		"schema_version": "v1"
	}`

	yamlA, err := compiler.Compile(context.Background(), jsonOrderA)
	if err != nil {
		t.Fatalf("Compile order A failed: %v", err)
	}
	yamlB, err := compiler.Compile(context.Background(), jsonOrderB)
	if err != nil {
		t.Fatalf("Compile order B failed: %v", err)
	}
	if yamlA != yamlB || domain.ComputeSHA256(yamlA) != domain.ComputeSHA256(yamlB) {
		t.Fatalf("expected byte-identical YAML & SHA-256;\nA:\n%s\nB:\n%s", yamlA, yamlB)
	}

	// Verify processor pipeline execution order was preserved (memory_limiter BEFORE batch).
	memIdx := strings.Index(yamlA, "- memory_limiter")
	batchIdx := strings.Index(yamlA, "- batch")
	if memIdx < 0 || batchIdx < 0 || memIdx >= batchIdx {
		t.Fatalf("expected memory_limiter before batch in pipeline processors, got:\n%s", yamlA)
	}

	// BRANCH[G03-P01-ArbitraryContribComponentCatalog]
	_, err = compiler.Compile(context.Background(), `{"schema_version":"v1","receivers":[{"type":"kafka"}],"exporters":[{"type":"nop"}],"pipelines":[{"signal":"metrics","receivers":["kafka"],"exporters":["nop"]}]}`)
	var be *brancherr.BranchError
	if !errors.As(err, &be) || be.Tag != "BRANCH[G03-P01-ArbitraryContribComponentCatalog]" {
		t.Fatalf("expected arbitrary component branch error, got %v", err)
	}

	// BRANCH[G03-P02-FallbackToRawYAML] on top-level connectors
	_, err = compiler.Compile(context.Background(), `{"schema_version":"v1","connectors":{},"receivers":[{"type":"nop"}],"exporters":[{"type":"nop"}],"pipelines":[{"signal":"metrics","receivers":["nop"],"exporters":["nop"]}]}`)
	if !errors.As(err, &be) || be.Tag != "BRANCH[G03-P02-FallbackToRawYAML]" || be.Fallback != "USE_RAW_YAML_EDITOR" {
		t.Fatalf("expected fallback to raw YAML on connectors, got %v", err)
	}

	// BRANCH[G03-P02-FallbackToRawYAML] on supervisor-managed opamp extension
	_, err = compiler.Compile(context.Background(), `{"schema_version":"v1","extensions":[{"type":"opamp"}],"receivers":[{"type":"nop"}],"exporters":[{"type":"nop"}],"pipelines":[{"signal":"metrics","receivers":["nop"],"exporters":["nop"]}]}`)
	if !errors.As(err, &be) || be.Tag != "BRANCH[G03-P02-FallbackToRawYAML]" {
		t.Fatalf("expected fallback on opamp extension, got %v", err)
	}

	// BRANCH[G03-P02-FallbackToRawYAML] on unknown component schema property
	_, err = compiler.Compile(context.Background(), `{"schema_version":"v1","receivers":[{"type":"nop","config":{"unsupported_flag":true}}],"exporters":[{"type":"nop"}],"pipelines":[{"signal":"metrics","receivers":["nop"],"exporters":["nop"]}]}`)
	if !errors.As(err, &be) || be.Tag != "BRANCH[G03-P02-FallbackToRawYAML]" {
		t.Fatalf("expected fallback on unsupported schema property, got %v", err)
	}

	// Signal mismatch fails cleanly with ErrInvalidConfig.
	_, err = compiler.Compile(context.Background(), `{"schema_version":"v1","receivers":[{"type":"redis","config":{"endpoint":"localhost:6379"}}],"exporters":[{"type":"nop"}],"pipelines":[{"signal":"traces","receivers":["redis"],"exporters":["nop"]}]}`)
	if !errors.Is(err, domain.ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig on signal mismatch, got %v", err)
	}
}

func TestMongoDBReceiverSchemaAndSecretGuards(t *testing.T) {
	repo, err := NewEmbeddedRepository()
	if err != nil {
		t.Fatalf("NewEmbeddedRepository failed: %v", err)
	}
	compiler, err := NewCompiler(repo)
	if err != nil {
		t.Fatalf("NewCompiler failed: %v", err)
	}
	guard := yamlparse.NewSecretGuard()

	// Missing required hosts field must fail with ErrInvalidConfig.
	_, err = compiler.Compile(context.Background(), `{"schema_version":"v1","receivers":[{"type":"mongodb","config":{"collection_interval":"30s"}}],"exporters":[{"type":"nop"}],"pipelines":[{"signal":"metrics","receivers":["mongodb"],"exporters":["nop"]}]}`)
	if !errors.Is(err, domain.ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig for mongodb missing hosts, got %v", err)
	}

	// Unsupported property must trigger safe fallback to Raw YAML editor.
	_, err = compiler.Compile(context.Background(), `{"schema_version":"v1","receivers":[{"type":"mongodb","config":{"hosts":[{"endpoint":"127.0.0.1:27017"}],"unsupported_opt":true}}],"exporters":[{"type":"nop"}],"pipelines":[{"signal":"metrics","receivers":["mongodb"],"exporters":["nop"]}]}`)
	var be *brancherr.BranchError
	if !errors.As(err, &be) || be.Tag != "BRANCH[G03-P02-FallbackToRawYAML]" || be.Fallback != "USE_RAW_YAML_EDITOR" {
		t.Fatalf("expected fallback to raw YAML for unsupported mongodb property, got %v", err)
	}

	// Signal mismatch (traces pipeline referencing metrics-only mongodb receiver).
	_, err = compiler.Compile(context.Background(), `{"schema_version":"v1","receivers":[{"type":"mongodb","config":{"hosts":[{"endpoint":"127.0.0.1:27017"}]}}],"exporters":[{"type":"nop"}],"pipelines":[{"signal":"traces","receivers":["mongodb"],"exporters":["nop"]}]}`)
	if !errors.Is(err, domain.ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig on mongodb signal mismatch, got %v", err)
	}

	// Plaintext password literal must be rejected by SecretGuard without leaking the secret value.
	const secretValue = "plain-secret-must-not-leak"
	compiled, err := compiler.Compile(context.Background(), `{"schema_version":"v1","receivers":[{"type":"mongodb","config":{"hosts":[{"endpoint":"127.0.0.1:27017"}],"username":"otel_monitor","password":"`+secretValue+`"}}],"exporters":[{"type":"nop"}],"pipelines":[{"signal":"metrics","receivers":["mongodb"],"exporters":["nop"]}]}`)
	if err != nil {
		t.Fatalf("expected compiler to produce YAML for SecretGuard inspection, got %v", err)
	}
	_, err = guard.Check(compiled)
	if err == nil {
		t.Fatalf("expected SecretGuard to reject plaintext mongodb password")
	}
	if strings.Contains(err.Error(), secretValue) {
		t.Fatalf("SecretGuard error leaked plaintext secret: %v", err)
	}
}

func TestAllStarterTemplatesValidateWithRealOtelcol(t *testing.T) {
	binPath := os.Getenv("FLEET_TEST_OTELCOL_BIN")
	if binPath == "" {
		t.Skip("FLEET_TEST_OTELCOL_BIN not set")
	}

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
	val := validator.NewOtelcolValidator(validator.Options{BinaryPath: binPath})

	page, err := repo.ListTemplates(context.Background(), port.TemplateListQuery{Limit: 20})
	if err != nil {
		t.Fatalf("ListTemplates failed: %v", err)
	}
	if len(page.Items) != 16 {
		t.Fatalf("expected 16 starter templates, got %d", len(page.Items))
	}

	for _, tmpl := range page.Items {
		t.Run(tmpl.TemplateID, func(t *testing.T) {
			draft, err := repo.Instantiate(context.Background(), tmpl.TemplateID, "")
			if err != nil {
				t.Fatalf("Instantiate failed: %v", err)
			}
			compiledYAML, err := compiler.Compile(context.Background(), draft.DraftJSON)
			if err != nil {
				t.Fatalf("Compile failed: %v", err)
			}
			envVars, err := guard.Check(compiledYAML)
			if err != nil {
				t.Fatalf("SecretGuard failed: %v", err)
			}
			if err := pathGuard.Check(compiledYAML); err != nil {
				t.Fatalf("PathGuard failed: %v", err)
			}
			refs, err := extractor.Extract(compiledYAML)
			if err != nil {
				t.Fatalf("Extractor failed: %v", err)
			}
			if !slices.Equal(refs, tmpl.RequiredComponents) {
				t.Fatalf("extracted components %+v != template %+v", refs, tmpl.RequiredComponents)
			}
			res, err := val.Validate(context.Background(), compiledYAML, envVars)
			if err != nil {
				t.Fatalf("OtelcolValidator error: %v", err)
			}
			if !res.Valid {
				t.Fatalf("template %s failed native otelcol validate: diagnostics=%v\nyaml:\n%s", tmpl.TemplateID, res.Diagnostics, compiledYAML)
			}
		})
	}
}
