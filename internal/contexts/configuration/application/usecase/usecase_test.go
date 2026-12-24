package usecase

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
	"github.com/AR-IMMS/fleet-manager/internal/shared/brancherr"
)

type stubGuard struct {
	envVars []string
	err     error
	called  bool
}

func (s *stubGuard) Check(string) ([]string, error) {
	s.called = true
	return s.envVars, s.err
}

type stubExtractor struct {
	items []domain.ComponentRef
	err   error
}

func (s *stubExtractor) Extract(string) ([]domain.ComponentRef, error) {
	return s.items, s.err
}

type stubValidator struct {
	res     port.ValidationResult
	err     error
	called  bool
	envVars []string
}

func (s *stubValidator) Validate(_ context.Context, _ string, envVars []string) (port.ValidationResult, error) {
	s.called = true
	s.envVars = envVars
	return s.res, s.err
}

type stubStore struct {
	bySHA map[string]domain.Revision
	byID  map[string]domain.Revision
	calls int
}

func newStubStore() *stubStore {
	return &stubStore{bySHA: map[string]domain.Revision{}, byID: map[string]domain.Revision{}}
}

func (s *stubStore) CreateOrGetBySHA256(_ context.Context, rev domain.Revision) (domain.Revision, bool, error) {
	s.calls++
	if existing, ok := s.bySHA[rev.SHA256]; ok {
		return existing, true, nil
	}
	s.bySHA[rev.SHA256] = rev
	s.byID[rev.RevisionID] = rev
	return rev, false, nil
}

func (s *stubStore) FindBySHA256(_ context.Context, sha256 string) (domain.Revision, bool, error) {
	rev, ok := s.bySHA[sha256]
	return rev, ok, nil
}

func (s *stubStore) GetByID(_ context.Context, id string) (domain.Revision, error) {
	rev, ok := s.byID[id]
	if !ok {
		return domain.Revision{}, domain.ErrRevisionNotFound
	}
	return rev, nil
}

func (s *stubStore) List(context.Context, port.RevisionListQuery) (port.RevisionPage, error) {
	out := make([]domain.Revision, 0, len(s.byID))
	for _, rev := range s.byID {
		out = append(out, rev)
	}
	return port.RevisionPage{Items: out}, nil
}

func TestCreateRevisionIdempotentAndNormalized(t *testing.T) {
	guard := &stubGuard{envVars: []string{"OTLP_TOKEN"}}
	extractor := &stubExtractor{items: []domain.ComponentRef{{Kind: "exporter", Type: "otlphttp"}, {Kind: "receiver", Type: "otlp"}}}
	validator := &stubValidator{res: port.ValidationResult{Valid: true}}
	store := newStubStore()
	fixedNow := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	uc := CreateRevisionUseCase{
		Guard:     guard,
		Extractor: extractor,
		Validator: validator,
		Store:     store,
		Now:       func() time.Time { return fixedNow },
	}

	res1, err := uc.Execute(context.Background(), CreateRevisionRequest{
		RawYAML:     "receivers:\r\n  otlp:\r\n",
		Name:        "  base-telemetry  ",
		Description: "base telemetry",
		ActorID:     "user-1",
	})
	if err != nil {
		t.Fatalf("first Execute failed: %v", err)
	}
	if res1.Deduplicated || res1.Revision.Source != domain.RevisionSourceRawYAML || res1.Revision.Status != domain.RevisionStatusValidated || res1.Revision.Name != "base-telemetry" {
		t.Fatalf("unexpected first revision: %+v", res1)
	}

	res2, err := uc.Execute(context.Background(), CreateRevisionRequest{
		RawYAML: "receivers:\n  otlp:\n",
		Name:    "ignored-duplicate-name",
		ActorID: "user-2",
	})
	if err != nil {
		t.Fatalf("second Execute failed: %v", err)
	}
	if !res2.Deduplicated || res2.Revision.RevisionID != res1.Revision.RevisionID || res2.Revision.Name != "base-telemetry" {
		t.Fatalf("expected deduplicated same revision preserving original name, got %+v", res2)
	}

	if _, err := uc.Execute(context.Background(), CreateRevisionRequest{
		RawYAML: "receivers:\n  otlp:\n",
		Name:    "   ",
		ActorID: "user-2",
	}); !errors.Is(err, domain.ErrInvalidRequest) {
		t.Fatalf("expected whitespace-only name rejected, got %v", err)
	}
}

func TestCreateRevisionRejectsSecretBeforeValidatorOrStore(t *testing.T) {
	guard := &stubGuard{err: domain.ErrSecretLiteralDetected("exporters.otlphttp.headers.authorization")}
	validator := &stubValidator{res: port.ValidationResult{Valid: true}}
	store := newStubStore()

	uc := CreateRevisionUseCase{
		Guard:     guard,
		Extractor: &stubExtractor{},
		Validator: validator,
		Store:     store,
	}
	_, err := uc.Execute(context.Background(), CreateRevisionRequest{RawYAML: "exporters:\n", ActorID: "user-1"})
	var be *brancherr.BranchError
	if !errors.As(err, &be) || be.Tag != "BRANCH[G02-P04-VaultKMSSecretInjection]" {
		t.Fatalf("expected BranchError for secret literal, got %v", err)
	}
	if validator.called || store.calls != 0 {
		t.Fatalf("validator and store must not execute when SecretGuard rejects")
	}
}

func TestCreateRevisionRejectsInvalidOtelConfigWithoutStoring(t *testing.T) {
	validator := &stubValidator{res: port.ValidationResult{Valid: false, Diagnostics: []string{"unknown receiver \"bad\""}}}
	store := newStubStore()

	uc := CreateRevisionUseCase{
		Guard:     &stubGuard{},
		Extractor: &stubExtractor{},
		Validator: validator,
		Store:     store,
	}
	_, err := uc.Execute(context.Background(), CreateRevisionRequest{RawYAML: "receivers:\n  bad:\n", ActorID: "user-1"})
	if !errors.Is(err, domain.ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig, got %v", err)
	}
	if store.calls != 0 {
		t.Fatalf("store must not be called on failed validation")
	}
}

func TestValidateConfigDryRunDoesNotRequireStore(t *testing.T) {
	validator := &stubValidator{res: port.ValidationResult{Valid: false, Diagnostics: []string{"invalid pipeline"}}}
	uc := ValidateConfigUseCase{
		Guard:     &stubGuard{envVars: []string{"OTLP_ENDPOINT", "AR_IMMS_AGENT_ID", "OTEL_GATEWAY_ENDPOINT"}},
		Extractor: &stubExtractor{items: []domain.ComponentRef{{Kind: "receiver", Type: "otlp"}}},
		Validator: validator,
	}
	report, err := uc.Execute(context.Background(), "receivers:\n  otlp:\n")
	if err != nil {
		t.Fatalf("ValidateConfig unexpected error: %v", err)
	}
	if report.Valid || len(report.Diagnostics) != 1 || len(validator.envVars) != 3 {
		t.Fatalf("unexpected validation report: %+v", report)
	}
	if !slices.Equal(report.ReferencedEnvVars, []string{"OTLP_ENDPOINT"}) {
		t.Fatalf("expected filtered referenced env vars [OTLP_ENDPOINT], got %v", report.ReferencedEnvVars)
	}
}

func TestQueryRevisionValidationAndNotFound(t *testing.T) {
	q := QueryRevisionUseCase{Store: newStubStore()}
	if _, err := q.Get(context.Background(), "not-a-uuid"); !errors.Is(err, domain.ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for invalid uuid, got %v", err)
	}
	if _, err := q.Get(context.Background(), "11111111-1111-4111-8111-111111111111"); !errors.Is(err, domain.ErrRevisionNotFound) {
		t.Fatalf("expected ErrRevisionNotFound, got %v", err)
	}
	if _, err := q.List(context.Background(), port.RevisionListQuery{Limit: 999}); !errors.Is(err, domain.ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for out-of-range limit, got %v", err)
	}
}
