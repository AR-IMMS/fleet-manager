package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"
)

const (
	// CollectorPackageName is the sole remote-upgradeable package in Phase 1.
	CollectorPackageName = "ar-imms-otelcol"
	maxPackageSizeBytes  = 256 << 20
)

var (
	// ErrPackageReleaseNotFound indicates no matching artifact release exists for (package_name, version, os, arch).
	ErrPackageReleaseNotFound = errors.New("matching package release not found")
	// ErrUnsupportedUpgradePackage indicates an unsupported binary package was requested.
	ErrUnsupportedUpgradePackage = errors.New("only ar-imms-otelcol remote binary upgrade is supported")
)

// PackageStatus mirrors OpAMP PackageStatusEnum phases over Mode B HTTP status reporting.
type PackageStatus string

const (
	PackageStatusInstallPending PackageStatus = "INSTALL_PENDING"
	PackageStatusDownloading    PackageStatus = "DOWNLOADING"
	PackageStatusInstalling     PackageStatus = "INSTALLING"
	PackageStatusInstalled      PackageStatus = "INSTALLED"
	PackageStatusInstallFailed  PackageStatus = "INSTALL_FAILED"
)

// DesiredPackageState tracks lifecycle of a per-agent upgrade directive.
type DesiredPackageState string

const (
	DesiredPackageStateActive    DesiredPackageState = "ACTIVE"
	DesiredPackageStateCompleted DesiredPackageState = "COMPLETED"
	DesiredPackageStateFailed    DesiredPackageState = "FAILED"
)

// PackageRelease describes a verified downloadable binary artifact for a target platform.
type PackageRelease struct {
	ReleaseID       string
	PackageName     string
	Version         string
	OS              string
	Arch            string
	ObjectKey       string
	DownloadURL     string
	SHA256          string
	SizeBytes       int64
	MinConfigCompat string
	PublishedAt     time.Time
	Deprecated      bool
}

// Validate checks package release invariants before storing or dispatching.
func (r PackageRelease) Validate() (PackageRelease, error) {
	clean := r
	clean.PackageName = strings.TrimSpace(r.PackageName)
	if clean.PackageName == "" {
		clean.PackageName = CollectorPackageName
	}
	if clean.PackageName != CollectorPackageName {
		return PackageRelease{}, ErrUnsupportedUpgradePackage
	}
	clean.Version = strings.TrimSpace(r.Version)
	if clean.Version == "" || len(clean.Version) > 64 || strings.ContainsAny(clean.Version, `/\`) {
		return PackageRelease{}, fmt.Errorf("%w: target_version must be 1..64 characters without slashes", ErrInvalidRequest)
	}
	clean.OS = strings.ToLower(strings.TrimSpace(r.OS))
	if clean.OS != "linux" && clean.OS != "windows" {
		return PackageRelease{}, fmt.Errorf("%w: package release os must be linux or windows", ErrInvalidRequest)
	}
	clean.Arch = strings.ToLower(strings.TrimSpace(r.Arch))
	if clean.Arch != "amd64" && clean.Arch != "arm64" {
		return PackageRelease{}, fmt.Errorf("%w: package release arch must be amd64 or arm64", ErrInvalidRequest)
	}
	clean.ObjectKey = strings.TrimLeft(strings.TrimSpace(r.ObjectKey), "/")
	clean.DownloadURL = strings.TrimSpace(r.DownloadURL)
	if clean.ObjectKey == "" && clean.DownloadURL == "" {
		return PackageRelease{}, fmt.Errorf("%w: package release requires object_key or download_url", ErrInvalidRequest)
	}
	if clean.DownloadURL != "" {
		if err := validateArtifactURL(clean.DownloadURL); err != nil {
			return PackageRelease{}, err
		}
	}
	clean.SHA256 = strings.ToLower(strings.TrimSpace(r.SHA256))
	digest, err := hex.DecodeString(clean.SHA256)
	if err != nil || len(digest) != sha256.Size {
		return PackageRelease{}, fmt.Errorf("%w: sha256 must be a 64-character hex digest", ErrInvalidRequest)
	}
	if clean.SizeBytes < 0 || clean.SizeBytes > maxPackageSizeBytes {
		return PackageRelease{}, fmt.Errorf("%w: size_bytes exceeds allowed maximum", ErrInvalidRequest)
	}
	return clean, nil
}

func validateArtifactURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() == "" || parsed.User != nil {
		return fmt.Errorf("%w: invalid artifact download_url", ErrInvalidRequest)
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme == "https" {
		return nil
	}
	if scheme == "http" && (strings.EqualFold(parsed.Hostname(), "localhost") || func() bool { ip := net.ParseIP(parsed.Hostname()); return ip != nil && ip.IsLoopback() }()) {
		return nil
	}
	return fmt.Errorf("%w: download_url must use https (or loopback http)", ErrInvalidRequest)
}

// AgentDesiredPackage stores the active Mode B upgrade directive for a single agent.
type AgentDesiredPackage struct {
	AgentID     string
	OperationID string
	PackageName string
	Version     string
	DownloadURL string
	SHA256      string
	SizeBytes   int64
	State       DesiredPackageState
	UpdatedAt   time.Time
}

// PackageStatusReport captures an agent's phase report during binary upgrade.
type PackageStatusReport struct {
	AgentID         string
	OperationID     string
	PackageName     string
	Status          PackageStatus
	AgentHasVersion string
	AgentHasHash    string
	ErrorMessage    string
	RolledBack      bool
}

// ParsePackageStatus normalizes and validates Mode B upgrade statuses.
func ParsePackageStatus(raw string) (PackageStatus, error) {
	switch PackageStatus(strings.ToUpper(strings.TrimSpace(raw))) {
	case PackageStatusInstallPending, PackageStatusDownloading, PackageStatusInstalling, PackageStatusInstalled, PackageStatusInstallFailed:
		return PackageStatus(strings.ToUpper(strings.TrimSpace(raw))), nil
	default:
		return "", fmt.Errorf("%w: unsupported package_status %q", ErrInvalidRequest, raw)
	}
}
