package http

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"github.com/go-chi/chi/v5"
)

type stubVerifier struct {
	principal domain.Principal
}

func (v stubVerifier) Verify(context.Context, string) (domain.Principal, error) {
	return v.principal, nil
}

type stubPerAgentDesired struct {
	pkg   port.PerAgentDesiredPackage
	found bool
}

func (s stubPerAgentDesired) GetActiveDesiredPackage(context.Context, string) (port.PerAgentDesiredPackage, bool, error) {
	return s.pkg, s.found, nil
}

type stubStatusRecorder struct {
	got []port.AgentPackageStatusReport
}

func (s *stubStatusRecorder) RecordPackageStatus(_ context.Context, report port.AgentPackageStatusReport) error {
	s.got = append(s.got, report)
	return nil
}

func TestDesiredPackageAndPackageStatusRoutes(t *testing.T) {
	t.Parallel()
	principal, err := domain.NewPrincipal("00000000-0000-4000-8000-000000000444", "00000000-0000-4000-8000-000000000445", "cred-1")
	if err != nil {
		t.Fatal(err)
	}
	recorder := &stubStatusRecorder{}
	routes, err := NewEnrollmentRoutes(&EnrollmentUseCases{
		Verifier: stubVerifier{principal: principal},
		PerAgentDesiredPackages: stubPerAgentDesired{
			found: true,
			pkg: port.PerAgentDesiredPackage{
				OperationID: "00000000-0000-4000-8000-000000000555",
				PackageName: "ar-imms-otelcol",
				Version:     "0.4.0",
				DownloadURL: "https://artifacts.example.com/otelcol",
				SHA256:      "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
				SizeBytes:   42,
			},
		},
		PackageStatusRecorder: recorder,
	})
	if err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	routes.Mount(r)

	req := httptest.NewRequest(http.MethodGet, "/v1/agents/self/desired-package?os=linux&arch=amd64", nil)
	req.Header.Set("Authorization", "Bearer opamp-secret-token-value-1234567890")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	var got desiredPackageResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.OperationID != "00000000-0000-4000-8000-000000000555" || got.SizeBytes != 42 || got.Version != "0.4.0" {
		t.Fatalf("unexpected desired package payload: %+v", got)
	}

	statusBody := []byte(`{"operation_id":"00000000-0000-4000-8000-000000000555","package_name":"ar-imms-otelcol","status":"DOWNLOADING"}`)
	postReq := httptest.NewRequest(http.MethodPost, "/v1/agents/self/package-status", bytes.NewReader(statusBody))
	postReq.Header.Set("Authorization", "Bearer opamp-secret-token-value-1234567890")
	postRec := httptest.NewRecorder()
	r.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d body=%s", postRec.Code, postRec.Body.String())
	}
	if len(recorder.got) != 1 || recorder.got[0].AgentID != "00000000-0000-4000-8000-000000000444" || recorder.got[0].Status != "DOWNLOADING" {
		t.Fatalf("unexpected recorded status: %+v", recorder.got)
	}
}
