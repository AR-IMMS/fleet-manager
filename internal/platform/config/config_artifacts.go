package config

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/platform/env"
)

// ArtifactsConfig controls S3-compatible artifact storage (MinIO locally, R2 in production)
// and optional release catalog seeding for remote binary updates.
type ArtifactsConfig struct {
	S3Endpoint          string        `json:"s3_endpoint" yaml:"s3_endpoint"`
	PublicEndpoint      string        `json:"public_endpoint" yaml:"public_endpoint"`
	S3Region            string        `json:"s3_region" yaml:"s3_region"`
	S3Bucket            string        `json:"s3_bucket" yaml:"s3_bucket"`
	S3UsePathStyle      bool          `json:"s3_use_path_style" yaml:"s3_use_path_style"`
	S3AccessKeyID       string        `json:"-" yaml:"-"`
	S3SecretAccessKey   string        `json:"-" yaml:"-"`
	PresignTTL          time.Duration `json:"presign_ttl" yaml:"presign_ttl"`
	PackageReleasesFile string        `json:"package_releases_file" yaml:"package_releases_file"`
	PackageReleasesJSON string        `json:"-" yaml:"-"`
}

func loadArtifactsConfig(reader env.Reader) (ArtifactsConfig, error) {
	var cfg ArtifactsConfig
	cfg.S3Endpoint = reader.Optional("FLEET_ARTIFACTS_S3_ENDPOINT")
	cfg.PublicEndpoint = reader.Optional("FLEET_ARTIFACTS_PUBLIC_ENDPOINT")
	cfg.S3Region = reader.Optional("FLEET_ARTIFACTS_S3_REGION")
	if strings.TrimSpace(cfg.S3Region) == "" {
		cfg.S3Region = "us-east-1"
	}
	cfg.S3Bucket = reader.Optional("FLEET_ARTIFACTS_S3_BUCKET")
	pathStyle, err := reader.Setting("FLEET_ARTIFACTS_S3_USE_PATH_STYLE", "true")
	if err != nil {
		return ArtifactsConfig{}, err
	}
	cfg.S3UsePathStyle, err = strconv.ParseBool(pathStyle)
	if err != nil {
		return ArtifactsConfig{}, fmt.Errorf("FLEET_ARTIFACTS_S3_USE_PATH_STYLE must be a boolean")
	}
	cfg.S3AccessKeyID = reader.Optional("FLEET_ARTIFACTS_S3_ACCESS_KEY_ID")
	cfg.S3SecretAccessKey = reader.Optional("FLEET_ARTIFACTS_S3_SECRET_ACCESS_KEY")
	cfg.PresignTTL, err = reader.Duration("FLEET_ARTIFACTS_PRESIGN_TTL", "15m")
	if err != nil {
		return ArtifactsConfig{}, err
	}
	cfg.PackageReleasesFile = reader.Optional("FLEET_PACKAGE_RELEASES_FILE")
	cfg.PackageReleasesJSON = reader.Optional("FLEET_PACKAGE_RELEASES_JSON")
	if err := cfg.Validate(); err != nil {
		return ArtifactsConfig{}, err
	}
	return cfg, nil
}

// Enabled reports whether S3 presigning credentials are configured.
func (c ArtifactsConfig) Enabled() bool {
	return strings.TrimSpace(c.S3Endpoint) != "" || strings.TrimSpace(c.PublicEndpoint) != "" ||
		strings.TrimSpace(c.S3Bucket) != "" || strings.TrimSpace(c.S3AccessKeyID) != "" ||
		strings.TrimSpace(c.S3SecretAccessKey) != ""
}

// Validate checks artifact S3 settings when partially or fully supplied.
func (c ArtifactsConfig) Validate() error {
	if c.PresignTTL <= 0 || c.PresignTTL > 7*24*time.Hour {
		return fmt.Errorf("FLEET_ARTIFACTS_PRESIGN_TTL must be between 1s and 168h")
	}
	if !c.Enabled() {
		return nil
	}
	if strings.TrimSpace(c.S3Bucket) == "" || strings.TrimSpace(c.S3AccessKeyID) == "" || strings.TrimSpace(c.S3SecretAccessKey) == "" {
		return fmt.Errorf("artifacts S3 config requires bucket, access_key_id, and secret_access_key")
	}
	for _, raw := range []string{c.S3Endpoint, c.PublicEndpoint} {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		parsed, err := url.Parse(strings.TrimSpace(raw))
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return fmt.Errorf("invalid artifacts endpoint URL %q", raw)
		}
	}
	if strings.TrimSpace(c.S3Endpoint) == "" && strings.TrimSpace(c.PublicEndpoint) == "" {
		return fmt.Errorf("artifacts S3 config requires an endpoint URL")
	}
	return nil
}
