package grpc

import (
	"context"
	"net"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/infrastructure/catalog"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/infrastructure/validator"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/infrastructure/yamlparse"
	fleetconfigv1 "github.com/AR-IMMS/fleet-manager/internal/gen/fleet/config/v1"
	"github.com/AR-IMMS/fleet-manager/internal/shared/brancherr"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

type memRevisionStore struct {
	bySHA map[string]domain.Revision
	byID  map[string]domain.Revision
}

func newMemRevisionStore() *memRevisionStore {
	return &memRevisionStore{bySHA: map[string]domain.Revision{}, byID: map[string]domain.Revision{}}
}

func (m *memRevisionStore) CreateOrGetBySHA256(_ context.Context, rev domain.Revision) (domain.Revision, bool, error) {
	if existing, ok := m.bySHA[rev.SHA256]; ok {
		return existing, true, nil
	}
	m.bySHA[rev.SHA256] = rev
	m.byID[rev.RevisionID] = rev
	return rev, false, nil
}

func (m *memRevisionStore) FindBySHA256(_ context.Context, sha256 string) (domain.Revision, bool, error) {
	rev, ok := m.bySHA[sha256]
	return rev, ok, nil
}

func (m *memRevisionStore) GetByID(_ context.Context, id string) (domain.Revision, error) {
	rev, ok := m.byID[id]
	if !ok {
		return domain.Revision{}, domain.ErrRevisionNotFound
	}
	return rev, nil
}

func (m *memRevisionStore) List(context.Context, port.RevisionListQuery) (port.RevisionPage, error) {
	items := make([]domain.Revision, 0, len(m.byID))
	for _, rev := range m.byID {
		items = append(items, rev)
	}
	return port.RevisionPage{Items: items}, nil
}

type fakeValidator struct {
	res port.ValidationResult
	err error
}

func (f fakeValidator) Validate(context.Context, string, []string) (port.ValidationResult, error) {
	return f.res, f.err
}

type stubConfigStore struct{}

func (stubConfigStore) CreateWithInitialRevision(context.Context, domain.Configuration, domain.Revision) (domain.Configuration, domain.Revision, error) {
	return domain.Configuration{}, domain.Revision{}, domain.ErrStoreUnavailable
}

func (stubConfigStore) GetByID(context.Context, string) (domain.Configuration, error) {
	return domain.Configuration{}, domain.ErrConfigurationNotFound
}

func (stubConfigStore) List(context.Context, port.ConfigurationListQuery) (port.ConfigurationPage, error) {
	return port.ConfigurationPage{}, nil
}

func (stubConfigStore) UpdateMetadata(context.Context, string, port.ConfigurationUpdatePatch) (domain.Configuration, error) {
	return domain.Configuration{}, domain.ErrConfigurationNotFound
}

func (stubConfigStore) AppendRevisionIfChanged(context.Context, string, domain.Revision) (domain.Revision, bool, error) {
	return domain.Revision{}, false, domain.ErrConfigurationNotFound
}

func (stubConfigStore) ListRevisionsByConfig(context.Context, port.ConfigurationRevisionListQuery) (port.RevisionPage, error) {
	return port.RevisionPage{}, nil
}

func dialBufConn(t *testing.T, val port.ConfigValidator) (fleetconfigv1.ConfigurationServiceClient, *memRevisionStore) {
	t.Helper()
	store := newMemRevisionStore()
	guard := yamlparse.NewSecretGuard()
	extractor := yamlparse.NewExtractor()
	catRepo, err := catalog.NewEmbeddedRepository()
	if err != nil {
		t.Fatalf("NewEmbeddedRepository failed: %v", err)
	}
	compiler, err := catalog.NewCompiler(catRepo)
	if err != nil {
		t.Fatalf("NewCompiler failed: %v", err)
	}

	handler, err := NewHandler(Dependencies{
		Create: usecase.CreateRevisionUseCase{
			Guard:     guard,
			Extractor: extractor,
			Validator: val,
			Store:     store,
		},
		Validate: usecase.ValidateConfigUseCase{
			Guard:     guard,
			Extractor: extractor,
			Validator: val,
		},
		Queries: usecase.QueryRevisionUseCase{Store: store, Guard: guard},
		Catalog: usecase.ListCatalogComponentsUseCase{Catalog: catRepo},
		Templates: usecase.TemplateUseCase{
			Templates: catRepo,
			Compiler:  compiler,
			Guard:     guard,
			Extractor: extractor,
		},
		Compose: usecase.ComposeRevisionUseCase{
			Compiler:  compiler,
			Guard:     guard,
			Extractor: extractor,
			Validator: val,
			Store:     store,
		},
		Configs: usecase.ConfigurationUseCase{
			ConfigStore: stubConfigStore{},
			RevStore:    store,
			Catalog:     catRepo,
			Compiler:    compiler,
			Guard:       guard,
			Extractor:   extractor,
			Validator:   val,
		},
	})
	if err != nil {
		t.Fatalf("NewHandler failed: %v", err)
	}

	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	handler.Register(srv)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() {
		srv.Stop()
		_ = lis.Close()
	})

	conn, err := grpc.NewClient(
		"passthrough:///bufconn",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
			return lis.Dial()
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("grpc.NewClient failed: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return fleetconfigv1.NewConfigurationServiceClient(conn), store
}

func TestConfigurationServiceActorSecretAndErrorDetails(t *testing.T) {
	client, _ := dialBufConn(t, fakeValidator{res: port.ValidationResult{Valid: true}})

	// 1. Missing actor ID fails closed with PermissionDenied.
	_, err := client.CreateRevision(context.Background(), &fleetconfigv1.CreateRevisionRequest{RawYaml: "receivers:\n  otlp:\n"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("expected PermissionDenied without actor metadata, got %v", err)
	}

	actorCtx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs(metadataActorIDKey, "admin-1"))

	// 2. Plaintext secret returns FailedPrecondition with ErrorInfo branchTag.
	_, err = client.CreateRevision(actorCtx, &fleetconfigv1.CreateRevisionRequest{
		RawYaml: "exporters:\n  otlphttp:\n    headers:\n      Authorization: Bearer leaked-secret-xyz\n",
	})
	st := status.Convert(err)
	if st.Code() != codes.FailedPrecondition {
		t.Fatalf("expected FailedPrecondition for secret literal, got %s (%v)", st.Code(), err)
	}
	if strings.Contains(st.Message(), "leaked-secret-xyz") {
		t.Fatalf("gRPC status message leaked secret literal: %q", st.Message())
	}
	var info *errdetails.ErrorInfo
	for _, detail := range st.Details() {
		if ei, ok := detail.(*errdetails.ErrorInfo); ok {
			info = ei
		}
	}
	if info == nil || info.Reason != "SECRET_LITERAL_REJECTED" || info.Metadata["branchTag"] != "BRANCH[G02-P04-VaultKMSSecretInjection]" {
		t.Fatalf("expected ErrorInfo with branchTag, got %+v", info)
	}

	// 3. Disallowed ${file:...} scheme fails InvalidArgument.
	_, err = client.ValidateConfig(actorCtx, &fleetconfigv1.ValidateConfigRequest{
		RawYaml: "exporters:\n  otlp:\n    endpoint: ${file:/etc/passwd}\n",
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("expected InvalidArgument for disallowed file scheme, got %v", err)
	}

	// 4. Deferred branch mapping produces Unimplemented + ErrorInfo.
	mapped := mapError(brancherr.NewDeferred("REVISION_IMMUTABLE", "BRANCH[G02-P03-RevisionDiffAndInPlaceEdit]", "immutable"))
	if status.Code(mapped) != codes.Unimplemented {
		t.Fatalf("expected Unimplemented for deferred branch, got %v", status.Code(mapped))
	}
}

func TestConfigurationServiceCreateGetListValidateRoundTrip(t *testing.T) {
	client, _ := dialBufConn(t, fakeValidator{res: port.ValidationResult{Valid: true}})
	actorCtx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs(metadataActorIDKey, "ops-engineer"))

	validYAML := `
extensions:
  bearertokenauth:
    token: ${env:OTLP_TOKEN}
receivers:
  otlp: {}
connectors:
  spanmetrics: {}
exporters:
  otlphttp: {}
service:
  extensions: [bearertokenauth]
  pipelines:
    traces:
      receivers: [otlp]
      exporters: [spanmetrics]
    metrics:
      receivers: [spanmetrics]
      exporters: [otlphttp]
`
	valResp, err := client.ValidateConfig(actorCtx, &fleetconfigv1.ValidateConfigRequest{RawYaml: validYAML})
	if err != nil {
		t.Fatalf("ValidateConfig failed: %v", err)
	}
	if !valResp.GetValid() || len(valResp.GetRequiredComponents()) == 0 {
		t.Fatalf("unexpected ValidateConfig response: %+v", valResp)
	}
	if len(valResp.GetReferencedEnvVars()) != 1 || valResp.GetReferencedEnvVars()[0] != "OTLP_TOKEN" {
		t.Fatalf("expected referenced_env_vars [OTLP_TOKEN], got %v", valResp.GetReferencedEnvVars())
	}

	c1, err := client.CreateRevision(actorCtx, &fleetconfigv1.CreateRevisionRequest{RawYaml: validYAML, Name: "  linux-prod-base  ", Description: "initial"})
	if err != nil {
		t.Fatalf("CreateRevision #1 failed: %v", err)
	}
	if c1.GetDeduplicated() || c1.GetRevision().GetCreatedBy() != "ops-engineer" || c1.GetRevision().GetName() != "linux-prod-base" {
		t.Fatalf("unexpected CreateRevision #1 response: %+v", c1)
	}

	c2, err := client.CreateRevision(actorCtx, &fleetconfigv1.CreateRevisionRequest{RawYaml: strings.ReplaceAll(validYAML, "\n", "\r\n"), Name: "ignored-name"})
	if err != nil {
		t.Fatalf("CreateRevision #2 failed: %v", err)
	}
	if !c2.GetDeduplicated() || c2.GetRevision().GetRevisionId() != c1.GetRevision().GetRevisionId() || c2.GetRevision().GetName() != "linux-prod-base" {
		t.Fatalf("expected CRLF-normalized deduplicated revision preserving name, got %+v", c2)
	}

	got, err := client.GetRevision(actorCtx, &fleetconfigv1.GetRevisionRequest{RevisionId: c1.GetRevision().GetRevisionId()})
	if err != nil || got.GetRevision().GetSha256() != c1.GetRevision().GetSha256() || got.GetRevision().GetName() != "linux-prod-base" {
		t.Fatalf("GetRevision mismatch: %v %+v", err, got)
	}

	listResp, err := client.ListRevisions(actorCtx, &fleetconfigv1.ListRevisionsRequest{Limit: 10})
	if err != nil || len(listResp.GetItems()) != 1 || listResp.GetItems()[0].GetName() != "linux-prod-base" {
		t.Fatalf("ListRevisions failed: %v %+v", err, listResp)
	}

	if _, err := client.CreateRevision(actorCtx, &fleetconfigv1.CreateRevisionRequest{RawYaml: validYAML, Name: "   "}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("expected InvalidArgument for whitespace-only name, got %v", err)
	}
}

func TestConfigurationServiceUnconfiguredValidatorFailsClosed(t *testing.T) {
	client, store := dialBufConn(t, validator.NewOtelcolValidator(validator.Options{}))
	actorCtx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs(metadataActorIDKey, "admin-1"))

	_, err := client.CreateRevision(actorCtx, &fleetconfigv1.CreateRevisionRequest{RawYaml: "receivers:\n  otlp:\n"})
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("expected Unavailable when validator binary unset, got %v", err)
	}
	if len(store.byID) != 0 {
		t.Fatalf("expected no stored revision on validator unavailability")
	}
}

func TestConfigurationServiceRealCollectorBinaryE2E(t *testing.T) {
	bin := strings.TrimSpace(os.Getenv("FLEET_TEST_OTELCOL_BIN"))
	if bin == "" {
		t.Skip("set FLEET_TEST_OTELCOL_BIN to run real OTel Collector gRPC E2E tests")
	}
	client, store := dialBufConn(t, validator.NewOtelcolValidator(validator.Options{
		BinaryPath: bin,
		Timeout:    10 * time.Second,
	}))
	actorCtx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs(metadataActorIDKey, "e2e-actor"))

	// 1. Valid OTel YAML with ${env:VAR} succeeds and stores validated revision.
	validYAML := `
receivers:
  otlp:
    protocols:
      grpc:
        endpoint: 127.0.0.1:4317
processors:
  batch: {}
exporters:
  otlphttp:
    endpoint: ${env:OTLP_ENDPOINT}
    headers:
      Authorization: Bearer ${env:OTLP_TOKEN}
service:
  pipelines:
    traces:
      receivers: [otlp]
      processors: [batch]
      exporters: [otlphttp]
`
	res, err := client.CreateRevision(actorCtx, &fleetconfigv1.CreateRevisionRequest{RawYaml: validYAML})
	if err != nil {
		t.Fatalf("real CreateRevision failed: %v", err)
	}
	if len(store.byID) != 1 || res.GetRevision().GetStatus() != fleetconfigv1.RevisionStatus_REVISION_STATUS_VALIDATED {
		t.Fatalf("expected validated stored revision, got %+v", res)
	}

	// 2. Invalid OTel receiver/pipeline returns InvalidArgument with otelcol stderr diagnostics.
	_, err = client.CreateRevision(actorCtx, &fleetconfigv1.CreateRevisionRequest{
		RawYaml: "receivers:\n  bogus_receiver:\nexporters:\n  debug: {}\nservice:\n  pipelines:\n    traces:\n      receivers: [bogus_receiver]\n      exporters: [debug]\n",
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("expected InvalidArgument from real otelcol, got %v", err)
	}
}

func TestConfigurationServiceCatalogTemplatesAndComposerE2E(t *testing.T) {
	client, store := dialBufConn(t, fakeValidator{res: port.ValidationResult{Valid: true}})

	// 1. ListCatalogComponents (read-only, no actor required)
	catAll, err := client.ListCatalogComponents(context.Background(), &fleetconfigv1.ListCatalogComponentsRequest{})
	if err != nil || catAll.GetCatalogVersion() != "v0.3.0" || len(catAll.GetItems()) != 26 {
		t.Fatalf("unexpected ListCatalogComponents response: %+v err=%v", catAll, err)
	}
	var sawDockerStats, sawHostMetrics, sawMongoDB, sawOpAMPManaged, sawJournaldLinux bool
	for _, item := range catAll.GetItems() {
		switch {
		case item.GetKind() == "receiver" && item.GetType() == "docker_stats":
			sawDockerStats = true
		case item.GetKind() == "receiver" && item.GetType() == "host_metrics":
			sawHostMetrics = true
		case item.GetKind() == "receiver" && item.GetType() == "mongodb":
			sawMongoDB = true
		case item.GetKind() == "receiver" && item.GetType() == "journald" && slices.Equal(item.GetPlatforms(), []string{"linux"}):
			sawJournaldLinux = true
		case item.GetKind() == "extension" && item.GetType() == "opamp" && item.GetSupervisorManaged():
			sawOpAMPManaged = true
		}
	}
	if !sawDockerStats || !sawHostMetrics || !sawMongoDB || !sawOpAMPManaged || !sawJournaldLinux {
		t.Fatalf("missing expected catalog flags docker_stats=%v host_metrics=%v mongodb=%v opamp=%v journald=%v", sawDockerStats, sawHostMetrics, sawMongoDB, sawOpAMPManaged, sawJournaldLinux)
	}

	// 2. ListTemplates pagination (16 starter templates)
	p1, err := client.ListTemplates(context.Background(), &fleetconfigv1.ListTemplatesRequest{Limit: 10})
	if err != nil || len(p1.GetItems()) != 10 || p1.GetNextCursor() == "" {
		t.Fatalf("unexpected templates page1: %+v err=%v", p1, err)
	}
	p2, err := client.ListTemplates(context.Background(), &fleetconfigv1.ListTemplatesRequest{Cursor: p1.GetNextCursor(), Limit: 10})
	if err != nil || len(p2.GetItems()) != 6 || p2.GetNextCursor() != "" {
		t.Fatalf("unexpected templates page2: %+v err=%v", p2, err)
	}
	var sawRedisMetrics, sawMongoDBMetrics bool
	for _, tpl := range append(p1.GetItems(), p2.GetItems()...) {
		if tpl.GetTemplateId() == "redis-metrics-otlp" && tpl.GetStack() == "redis" && tpl.GetSignal() == "metrics" {
			sawRedisMetrics = true
		}
		if tpl.GetTemplateId() == "mongodb-metrics-otlp" && tpl.GetStack() == "mongodb" && tpl.GetSignal() == "metrics" {
			sawMongoDBMetrics = true
		}
	}
	if !sawRedisMetrics || !sawMongoDBMetrics {
		t.Fatalf("expected redis-metrics-otlp and mongodb-metrics-otlp stack/signal metadata in ListTemplates (redis=%v mongodb=%v)", sawRedisMetrics, sawMongoDBMetrics)
	}

	// 3. InstantiateTemplate Copy-on-Create + inherit_live branch guard
	_, err = client.InstantiateTemplate(context.Background(), &fleetconfigv1.InstantiateTemplateRequest{
		TemplateId:  "host-metrics-otlp",
		InheritLive: true,
	})
	if status.Code(err) != codes.Unimplemented || extractBranchTag(err) != "BRANCH[G03-P01-LiveTemplateInheritance]" {
		t.Fatalf("expected Unimplemented + BRANCH[G03-P01-LiveTemplateInheritance], got %v", err)
	}

	inst, err := client.InstantiateTemplate(context.Background(), &fleetconfigv1.InstantiateTemplateRequest{
		TemplateId: "host-metrics-otlp",
		ParamsJson: `{"collection_interval":"15s"}`,
	})
	if err != nil || !strings.Contains(inst.GetRawYamlPreview(), "15s") || len(inst.GetRequiredComponents()) == 0 {
		t.Fatalf("unexpected InstantiateTemplate response: %+v err=%v", inst, err)
	}

	// 4. ComposeRevision dry_run=true works without actor metadata and does not persist.
	dry, err := client.ComposeRevision(context.Background(), &fleetconfigv1.ComposeRevisionRequest{
		ComposerJson: inst.GetDraftJson(),
		DryRun:       true,
	})
	if err != nil || !dry.GetValid() || dry.GetRevision() != nil || len(store.byID) != 0 {
		t.Fatalf("unexpected dry_run ComposeRevision response: %+v store=%d err=%v", dry, len(store.byID), err)
	}

	// 5. ComposeRevision dry_run=false requires actor metadata.
	_, err = client.ComposeRevision(context.Background(), &fleetconfigv1.ComposeRevisionRequest{
		ComposerJson: inst.GetDraftJson(),
		DryRun:       false,
	})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("expected PermissionDenied for non-dry-run without actor, got %v", err)
	}

	// 6. ComposeRevision dry_run=false with actor persists REVISION_SOURCE_COMPOSER and deduplicates shuffled JSON.
	actorCtx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs(metadataActorIDKey, "composer-user"))
	c1, err := client.ComposeRevision(actorCtx, &fleetconfigv1.ComposeRevisionRequest{
		ComposerJson: inst.GetDraftJson(),
		DryRun:       false,
		Name:         "  host-metrics-composer  ",
		Description:  "Host metrics composer revision",
	})
	if err != nil || !c1.GetValid() || c1.GetDeduplicated() || c1.GetRevision() == nil {
		t.Fatalf("unexpected ComposeRevision #1: %+v err=%v", c1, err)
	}
	if c1.GetRevision().GetSource() != fleetconfigv1.RevisionSource_REVISION_SOURCE_COMPOSER || c1.GetRevision().GetName() != "host-metrics-composer" {
		t.Fatalf("expected REVISION_SOURCE_COMPOSER with trimmed name, got %v %q", c1.GetRevision().GetSource(), c1.GetRevision().GetName())
	}

	shuffledJSON := `{
		"pipelines": [{"exporters": ["otlp_http"], "processors": ["memory_limiter", "resource_detection", "batch"], "receivers": ["host_metrics"], "signal": "metrics"}],
		"exporters": [{"config": {"auth": {"authenticator": "bearertokenauth/otlp"}, "compression": "gzip", "encoding": "proto", "endpoint": "https://${env:OTEL_GATEWAY_ENDPOINT}", "tls": {"ca_file": "${env:AR_IMMS_OTLP_CA_FILE}", "insecure": false}}, "type": "otlp_http"}],
		"extensions": [{"config": {"filename": "${env:AR_IMMS_OTLP_TOKEN_FILE}"}, "name": "otlp", "type": "bearertokenauth"}],
		"processors": [{"config": {"spike_limit_mib": 64, "limit_mib": 256, "check_interval": "5s"}, "type": "memory_limiter"}, {"config": {"override": false, "detectors": ["system", "env"]}, "type": "resource_detection"}, {"config": {"timeout": "5s", "send_batch_size": 512}, "type": "batch"}],
		"receivers": [{"config": {"scrapers": {"network": {}, "memory": {}, "load": {}, "filesystem": {}, "disk": {}, "cpu": {}}, "collection_interval": "15s"}, "type": "host_metrics"}],
		"schema_version": "v1"
	}`
	c2, err := client.ComposeRevision(actorCtx, &fleetconfigv1.ComposeRevisionRequest{
		ComposerJson: shuffledJSON,
		DryRun:       false,
	})
	if err != nil || !c2.GetDeduplicated() || c2.GetRevision().GetRevisionId() != c1.GetRevision().GetRevisionId() {
		t.Fatalf("expected deterministic SHA-256 deduplication across shuffled JSON keys, c2=%+v err=%v", c2, err)
	}

	// 7. Unknown component -> Unimplemented + BRANCH[G03-P01-ArbitraryContribComponentCatalog].
	_, err = client.ComposeRevision(actorCtx, &fleetconfigv1.ComposeRevisionRequest{
		ComposerJson: `{"schema_version":"v1","receivers":[{"type":"kafka"}],"exporters":[{"type":"nop"}],"pipelines":[{"signal":"metrics","receivers":["kafka"],"exporters":["nop"]}]}`,
		DryRun:       true,
	})
	if status.Code(err) != codes.Unimplemented || extractBranchTag(err) != "BRANCH[G03-P01-ArbitraryContribComponentCatalog]" {
		t.Fatalf("expected ArbitraryContribComponentCatalog branch, got %v", err)
	}

	// 8. Unsupported top-level key -> FailedPrecondition + BRANCH[G03-P02-FallbackToRawYAML].
	_, err = client.ComposeRevision(actorCtx, &fleetconfigv1.ComposeRevisionRequest{
		ComposerJson: `{"schema_version":"v1","connectors":{},"receivers":[{"type":"nop"}],"exporters":[{"type":"nop"}],"pipelines":[{"signal":"metrics","receivers":["nop"],"exporters":["nop"]}]}`,
		DryRun:       true,
	})
	if status.Code(err) != codes.FailedPrecondition || extractBranchTag(err) != "BRANCH[G03-P02-FallbackToRawYAML]" {
		t.Fatalf("expected FallbackToRawYAML branch, got %v", err)
	}

	// 9. Plaintext secret in composer config -> FailedPrecondition + BRANCH[G02-P04-VaultKMSSecretInjection].
	_, err = client.ComposeRevision(actorCtx, &fleetconfigv1.ComposeRevisionRequest{
		ComposerJson: `{"schema_version":"v1","receivers":[{"type":"nop"}],"exporters":[{"type":"otlp_http","config":{"endpoint":"https://collector.example:4318","headers":{"Authorization":"Bearer leaked-composer-token"}}}],"pipelines":[{"signal":"metrics","receivers":["nop"],"exporters":["otlp_http"]}]}`,
		DryRun:       true,
	})
	if status.Code(err) != codes.FailedPrecondition || extractBranchTag(err) != "BRANCH[G02-P04-VaultKMSSecretInjection]" {
		t.Fatalf("expected SecretLiteralDetected branch, got %v", err)
	}

	// 10. InstantiateTemplateBundle (Redis metrics + logs) + Compose + GetRevision expose referenced_env_vars.
	bundle, err := client.InstantiateTemplateBundle(context.Background(), &fleetconfigv1.InstantiateTemplateBundleRequest{
		Items: []*fleetconfigv1.TemplateBundleItem{
			{TemplateId: "redis-metrics-otlp", ParamsJson: `{}`},
			{TemplateId: "redis-logs-otlp", ParamsJson: `{}`},
		},
	})
	if err != nil || !slices.Equal(bundle.GetReferencedEnvVars(), []string{"REDIS_PASSWORD"}) {
		t.Fatalf("unexpected InstantiateTemplateBundle response: %+v err=%v", bundle, err)
	}
	dryBundle, err := client.ComposeRevision(context.Background(), &fleetconfigv1.ComposeRevisionRequest{
		ComposerJson: bundle.GetDraftJson(),
		DryRun:       true,
	})
	if err != nil || !dryBundle.GetValid() || !slices.Equal(dryBundle.GetReferencedEnvVars(), []string{"REDIS_PASSWORD"}) {
		t.Fatalf("unexpected dry_run bundle compose: %+v err=%v", dryBundle, err)
	}
	savedBundle, err := client.ComposeRevision(actorCtx, &fleetconfigv1.ComposeRevisionRequest{
		ComposerJson: bundle.GetDraftJson(),
		DryRun:       false,
		Description:  "Redis metrics and logs bundle",
	})
	if err != nil || !slices.Equal(savedBundle.GetReferencedEnvVars(), []string{"REDIS_PASSWORD"}) || !slices.Equal(savedBundle.GetRevision().GetReferencedEnvVars(), []string{"REDIS_PASSWORD"}) {
		t.Fatalf("unexpected saved bundle compose: %+v err=%v", savedBundle, err)
	}
	fetchedBundle, err := client.GetRevision(context.Background(), &fleetconfigv1.GetRevisionRequest{
		RevisionId: savedBundle.GetRevision().GetRevisionId(),
	})
	if err != nil || !slices.Equal(fetchedBundle.GetRevision().GetReferencedEnvVars(), []string{"REDIS_PASSWORD"}) {
		t.Fatalf("expected GetRevision to return referenced_env_vars [REDIS_PASSWORD], got %+v err=%v", fetchedBundle, err)
	}

	// 11. Bundle conflict returns InvalidArgument with TEMPLATE_BUNDLE_CONFLICT ErrorInfo reason.
	_, err = client.InstantiateTemplateBundle(context.Background(), &fleetconfigv1.InstantiateTemplateBundleRequest{
		Items: []*fleetconfigv1.TemplateBundleItem{
			{TemplateId: "redis-metrics-otlp", ParamsJson: `{}`},
			{TemplateId: "local-otlp-traces-logs", ParamsJson: `{}`},
		},
	})
	if status.Code(err) != codes.InvalidArgument || extractErrorReason(err) != "TEMPLATE_BUNDLE_CONFLICT" {
		t.Fatalf("expected InvalidArgument + TEMPLATE_BUNDLE_CONFLICT, got %v", err)
	}
}

func extractErrorReason(err error) string {
	for _, detail := range status.Convert(err).Details() {
		if ei, ok := detail.(*errdetails.ErrorInfo); ok {
			return ei.GetReason()
		}
	}
	return ""
}

func extractBranchTag(err error) string {
	for _, detail := range status.Convert(err).Details() {
		if ei, ok := detail.(*errdetails.ErrorInfo); ok {
			return ei.GetMetadata()["branchTag"]
		}
	}
	return ""
}
