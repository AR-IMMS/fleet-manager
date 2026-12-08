package grpc

import (
	"context"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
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

func dialBufConn(t *testing.T, val port.ConfigValidator) (fleetconfigv1.ConfigurationServiceClient, *memRevisionStore) {
	t.Helper()
	store := newMemRevisionStore()
	guard := yamlparse.NewSecretGuard()
	extractor := yamlparse.NewExtractor()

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
		Queries: usecase.QueryRevisionUseCase{Store: store},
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

	c1, err := client.CreateRevision(actorCtx, &fleetconfigv1.CreateRevisionRequest{RawYaml: validYAML, Description: "initial"})
	if err != nil {
		t.Fatalf("CreateRevision #1 failed: %v", err)
	}
	if c1.GetDeduplicated() || c1.GetRevision().GetCreatedBy() != "ops-engineer" {
		t.Fatalf("unexpected CreateRevision #1 response: %+v", c1)
	}

	c2, err := client.CreateRevision(actorCtx, &fleetconfigv1.CreateRevisionRequest{RawYaml: strings.ReplaceAll(validYAML, "\n", "\r\n")})
	if err != nil {
		t.Fatalf("CreateRevision #2 failed: %v", err)
	}
	if !c2.GetDeduplicated() || c2.GetRevision().GetRevisionId() != c1.GetRevision().GetRevisionId() {
		t.Fatalf("expected CRLF-normalized deduplicated revision, got %+v", c2)
	}

	got, err := client.GetRevision(actorCtx, &fleetconfigv1.GetRevisionRequest{RevisionId: c1.GetRevision().GetRevisionId()})
	if err != nil || got.GetRevision().GetSha256() != c1.GetRevision().GetSha256() {
		t.Fatalf("GetRevision mismatch: %v %+v", err, got)
	}

	listResp, err := client.ListRevisions(actorCtx, &fleetconfigv1.ListRevisionsRequest{Limit: 10})
	if err != nil || len(listResp.GetItems()) != 1 {
		t.Fatalf("ListRevisions failed: %v %+v", err, listResp)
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
