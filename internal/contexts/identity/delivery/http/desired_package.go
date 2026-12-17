package http

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
)

// DesiredPackageEntry describes the target binary package for one OS/architecture.
type DesiredPackageEntry struct {
	PackageName string `json:"package_name"`
	Version     string `json:"version"`
	DownloadURL string `json:"download_url"`
	SHA256      string `json:"sha256"`
}

// DesiredPackageCatalog maps "<os>/<arch>" (or "default") to desired binary packages.
type DesiredPackageCatalog struct {
	byTarget map[string]DesiredPackageEntry
}

// LoadDesiredPackageCatalog loads and validates desired package metadata from a JSON
// file path or inline JSON string. Empty inputs return an empty catalog (204 responses).
func LoadDesiredPackageCatalog(filePath, rawJSON string) (*DesiredPackageCatalog, error) {
	raw := strings.TrimSpace(rawJSON)
	if raw == "" && strings.TrimSpace(filePath) != "" {
		data, err := os.ReadFile(strings.TrimSpace(filePath))
		if err != nil {
			return nil, fmt.Errorf("read desired package catalog: %w", err)
		}
		raw = strings.TrimSpace(string(data))
	}
	if raw == "" {
		return &DesiredPackageCatalog{byTarget: map[string]DesiredPackageEntry{}}, nil
	}
	var decoded map[string]DesiredPackageEntry
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		return nil, fmt.Errorf("parse desired package catalog: %w", err)
	}
	entries := make(map[string]DesiredPackageEntry, len(decoded))
	for target, entry := range decoded {
		normTarget := strings.ToLower(strings.TrimSpace(target))
		if normTarget == "" {
			return nil, fmt.Errorf("desired package catalog target key must not be empty")
		}
		clean, err := validateDesiredPackageEntry(entry)
		if err != nil {
			return nil, fmt.Errorf("desired package %q: %w", target, err)
		}
		entries[normTarget] = clean
	}
	return &DesiredPackageCatalog{byTarget: entries}, nil
}

// Lookup finds the desired package for osName/arch, falling back to "default".
func (c *DesiredPackageCatalog) Lookup(osName, arch string) (DesiredPackageEntry, bool) {
	if c == nil || len(c.byTarget) == 0 {
		return DesiredPackageEntry{}, false
	}
	normOS := strings.ToLower(strings.TrimSpace(osName))
	normArch := strings.ToLower(strings.TrimSpace(arch))
	if normOS != "" && normArch != "" {
		if entry, ok := c.byTarget[normOS+"/"+normArch]; ok {
			return entry, true
		}
	}
	if entry, ok := c.byTarget["default"]; ok {
		return entry, true
	}
	return DesiredPackageEntry{}, false
}

func validateDesiredPackageEntry(entry DesiredPackageEntry) (DesiredPackageEntry, error) {
	clean := DesiredPackageEntry{
		PackageName: strings.TrimSpace(entry.PackageName),
		Version:     strings.TrimSpace(entry.Version),
		DownloadURL: strings.TrimSpace(entry.DownloadURL),
		SHA256:      strings.ToLower(strings.TrimSpace(entry.SHA256)),
	}
	if clean.PackageName == "" || len(clean.PackageName) > 64 {
		return DesiredPackageEntry{}, fmt.Errorf("package_name must be 1..64 characters")
	}
	if clean.Version == "" || len(clean.Version) > 64 || strings.ContainsAny(clean.Version, `/\`) {
		return DesiredPackageEntry{}, fmt.Errorf("version is invalid")
	}
	parsed, err := url.Parse(clean.DownloadURL)
	if err != nil || parsed.Hostname() == "" || parsed.User != nil {
		return DesiredPackageEntry{}, fmt.Errorf("download_url is invalid")
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "https" && (scheme != "http" || !isLoopbackHostname(parsed.Hostname())) {
		return DesiredPackageEntry{}, fmt.Errorf("download_url must use https")
	}
	digest, err := hex.DecodeString(clean.SHA256)
	if err != nil || len(digest) != sha256.Size {
		return DesiredPackageEntry{}, fmt.Errorf("sha256 must be a 64-character hex digest")
	}
	return clean, nil
}

func isLoopbackHostname(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// DesiredPackageHandler serves agent-authenticated desired binary upgrade metadata.
type DesiredPackageHandler struct {
	verifier port.IdentityVerifier
	perAgent port.PerAgentDesiredPackageReader
	catalog  *DesiredPackageCatalog
}

type desiredPackageResponse struct {
	SchemaVersion int    `json:"schema_version"`
	OperationID   string `json:"operation_id,omitempty"`
	PackageName   string `json:"package_name"`
	Version       string `json:"version"`
	DownloadURL   string `json:"download_url"`
	SHA256        string `json:"sha256"`
	SizeBytes     int64  `json:"size_bytes,omitempty"`
}

func (h *DesiredPackageHandler) desiredPackage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if h.verifier == nil {
		writeEnrollmentProblem(w, r, http.StatusServiceUnavailable, "TEMPORARY_UNAVAILABLE", "Credential verification is unavailable.")
		return
	}
	token, ok := bearerHeaderToken(r.Header.Get("Authorization"))
	if !ok {
		writeEnrollmentProblem(w, r, http.StatusUnauthorized, "CREDENTIAL_REJECTED", "Missing or invalid OpAMP bearer token.")
		return
	}
	principal, err := h.verifier.Verify(r.Context(), token)
	if err != nil {
		writeEnrollmentProblem(w, r, http.StatusUnauthorized, "CREDENTIAL_REJECTED", "The OpAMP credential could not be verified.")
		return
	}
	if h.perAgent != nil {
		perAgentPkg, foundPerAgent, lookupErr := h.perAgent.GetActiveDesiredPackage(r.Context(), principal.AgentID().String())
		if lookupErr == nil && foundPerAgent {
			writeEnrollmentJSON(w, r, http.StatusOK, desiredPackageResponse{
				SchemaVersion: 1,
				OperationID:   perAgentPkg.OperationID,
				PackageName:   perAgentPkg.PackageName,
				Version:       perAgentPkg.Version,
				DownloadURL:   perAgentPkg.DownloadURL,
				SHA256:        perAgentPkg.SHA256,
				SizeBytes:     perAgentPkg.SizeBytes,
			})
			return
		}
	}
	osName := r.URL.Query().Get("os")
	arch := r.URL.Query().Get("arch")
	entry, found := h.catalog.Lookup(osName, arch)
	if !found {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeEnrollmentJSON(w, r, http.StatusOK, desiredPackageResponse{
		SchemaVersion: 1,
		PackageName:   entry.PackageName,
		Version:       entry.Version,
		DownloadURL:   entry.DownloadURL,
		SHA256:        entry.SHA256,
	})
}
