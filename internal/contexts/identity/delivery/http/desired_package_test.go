package http

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"github.com/go-chi/chi/v5"
)

func TestDesiredPackageRouteAuthAndLookup(t *testing.T) {
	agentID := "bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5"
	parsedID, _ := domain.ParseAgentID(agentID)
	principal, _ := domain.NewPrincipal(parsedID.String(), "enroll-1", "cred-opamp-1")

	catalogJSON := `{
		"linux/arm64": {
			"package_name": "agentctl",
			"version": "0.2.1",
			"download_url": "https://mirror.internal.example/agentctl_0.2.1_linux_arm64",
			"sha256": "` + strings.Repeat("a", 64) + `"
		},
		"default": {
			"package_name": "agentctl",
			"version": "0.2.0",
			"download_url": "https://mirror.internal.example/agentctl_0.2.0_linux_amd64",
			"sha256": "` + strings.Repeat("b", 64) + `"
		}
	}`
	catalog, err := LoadDesiredPackageCatalog("", catalogJSON)
	if err != nil {
		t.Fatalf("LoadDesiredPackageCatalog: %v", err)
	}

	routes, err := NewEnrollmentRoutes(&EnrollmentUseCases{
		Verifier:        stubOpAMPVerifier{principal: principal},
		DesiredPackages: catalog,
	})
	if err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	routes.Mount(r)

	// Missing bearer fails 401.
	req := httptest.NewRequest(http.MethodGet, "/v1/agents/self/desired-package?os=linux&arch=arm64", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without bearer, got %d", rec.Code)
	}

	// Matching linux/arm64 returns 200 with Cache-Control: no-store.
	req = httptest.NewRequest(http.MethodGet, "/v1/agents/self/desired-package?os=linux&arch=arm64", nil)
	req.Header.Set("Authorization", "Bearer opamp-secret-012345678901234567890123456789")
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected Cache-Control: no-store, got %q", rec.Header().Get("Cache-Control"))
	}
	var got desiredPackageResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.SchemaVersion != 1 || got.PackageName != "agentctl" || got.Version != "0.2.1" || got.SHA256 != strings.Repeat("a", 64) {
		t.Fatalf("unexpected desiredPackage response: %+v", got)
	}

	// Unmatched target falls back to "default".
	req = httptest.NewRequest(http.MethodGet, "/v1/agents/self/desired-package?os=windows&arch=amd64", nil)
	req.Header.Set("Authorization", "Bearer opamp-secret-012345678901234567890123456789")
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 fallback, got %d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Version != "0.2.0" {
		t.Fatalf("expected default fallback 0.2.0, got %+v", got)
	}

	// Empty catalog returns 204 No Content.
	emptyCatalog, _ := LoadDesiredPackageCatalog("", "")
	emptyRoutes, _ := NewEnrollmentRoutes(&EnrollmentUseCases{
		Verifier:        stubOpAMPVerifier{principal: principal},
		DesiredPackages: emptyCatalog,
	})
	er := chi.NewRouter()
	emptyRoutes.Mount(er)
	req = httptest.NewRequest(http.MethodGet, "/v1/agents/self/desired-package?os=linux&arch=amd64", nil)
	req.Header.Set("Authorization", "Bearer opamp-secret-012345678901234567890123456789")
	rec = httptest.NewRecorder()
	er.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 when empty catalog, got %d", rec.Code)
	}
}

func TestLoadDesiredPackageCatalogRejectsInvalidInputs(t *testing.T) {
	if _, err := LoadDesiredPackageCatalog("", `{"linux/amd64":{"package_name":"agentctl","version":"1.0","download_url":"http://insecure.example/bin","sha256":"`+strings.Repeat("a", 64)+`"}}`); err == nil {
		t.Fatal("expected non-https non-loopback url to fail")
	}
	if _, err := LoadDesiredPackageCatalog("", `{"linux/amd64":{"package_name":"agentctl","version":"1.0","download_url":"https://ok.example/bin","sha256":"short"}}`); err == nil {
		t.Fatal("expected invalid sha256 to fail")
	}
}
