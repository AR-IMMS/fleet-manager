package config

import (
	"strings"
	"testing"
	"time"
)

func TestLoadArtifactsConfigDefaults(t *testing.T) {
	reader := newTestEnvReader(t, map[string]string{})
	cfg, err := loadArtifactsConfig(reader)
	if err != nil {
		t.Fatalf("loadArtifactsConfig() failed: %v", err)
	}
	if cfg.Enabled() {
		t.Fatalf("expected ArtifactsConfig to be disabled by default, got %+v", cfg)
	}
	if cfg.S3Region != "us-east-1" {
		t.Fatalf("expected default S3Region %q, got %q", "us-east-1", cfg.S3Region)
	}
	if !cfg.S3UsePathStyle {
		t.Fatalf("expected default S3UsePathStyle to be true")
	}
	if cfg.PresignTTL != 15*time.Minute {
		t.Fatalf("expected default PresignTTL 15m, got %s", cfg.PresignTTL)
	}
}

func TestLoadArtifactsConfigDisabledWithProductionPlaceholders(t *testing.T) {
	values := map[string]string{
		"FLEET_ARTIFACTS_S3_ENDPOINT":          "",
		"FLEET_ARTIFACTS_PUBLIC_ENDPOINT":      "",
		"FLEET_ARTIFACTS_S3_BUCKET":            "",
		"FLEET_ARTIFACTS_S3_ACCESS_KEY_ID":     "",
		"FLEET_ARTIFACTS_S3_SECRET_ACCESS_KEY": "",
		"FLEET_ARTIFACTS_S3_REGION":            "auto",
		"FLEET_ARTIFACTS_S3_USE_PATH_STYLE":    "false",
		"FLEET_ARTIFACTS_PRESIGN_TTL":          "15m",
	}
	cfg, err := loadArtifactsConfig(newTestEnvReader(t, values))
	if err != nil {
		t.Fatalf("loadArtifactsConfig() failed: %v", err)
	}
	if cfg.Enabled() {
		t.Fatalf("expected ArtifactsConfig to be disabled when endpoints/bucket/credentials are empty")
	}
	if cfg.S3Region != "auto" {
		t.Fatalf("expected S3Region %q, got %q", "auto", cfg.S3Region)
	}
	if cfg.S3UsePathStyle {
		t.Fatalf("expected S3UsePathStyle to be false")
	}
	if cfg.PresignTTL != 15*time.Minute {
		t.Fatalf("expected PresignTTL 15m, got %s", cfg.PresignTTL)
	}
}

func TestLoadArtifactsConfigRejectsPartialOrInvalid(t *testing.T) {
	cases := []struct {
		name        string
		env         map[string]string
		errContains string
	}{
		{
			name: "bucket only",
			env: map[string]string{
				"FLEET_ARTIFACTS_S3_BUCKET": "ar-imms-artifacts",
			},
			errContains: "artifacts S3 config requires bucket, access_key_id, and secret_access_key",
		},
		{
			name: "endpoint without credentials",
			env: map[string]string{
				"FLEET_ARTIFACTS_S3_ENDPOINT": "https://account.r2.cloudflarestorage.com",
				"FLEET_ARTIFACTS_S3_BUCKET":   "ar-imms-artifacts",
			},
			errContains: "artifacts S3 config requires bucket, access_key_id, and secret_access_key",
		},
		{
			name: "bucket and credentials without endpoint",
			env: map[string]string{
				"FLEET_ARTIFACTS_S3_BUCKET":            "ar-imms-artifacts",
				"FLEET_ARTIFACTS_S3_ACCESS_KEY_ID":     "test-access-key",
				"FLEET_ARTIFACTS_S3_SECRET_ACCESS_KEY": "test-secret-key",
			},
			errContains: "artifacts S3 config requires an endpoint URL",
		},
		{
			name: "invalid path style boolean",
			env: map[string]string{
				"FLEET_ARTIFACTS_S3_USE_PATH_STYLE": "maybe",
			},
			errContains: "FLEET_ARTIFACTS_S3_USE_PATH_STYLE must be a boolean",
		},
		{
			name: "presign ttl zero",
			env: map[string]string{
				"FLEET_ARTIFACTS_PRESIGN_TTL": "0s",
			},
			errContains: "FLEET_ARTIFACTS_PRESIGN_TTL must be between 1s and 168h",
		},
		{
			name: "presign ttl too large",
			env: map[string]string{
				"FLEET_ARTIFACTS_PRESIGN_TTL": "200h",
			},
			errContains: "FLEET_ARTIFACTS_PRESIGN_TTL must be between 1s and 168h",
		},
		{
			name: "invalid endpoint scheme",
			env: map[string]string{
				"FLEET_ARTIFACTS_S3_ENDPOINT":          "ftp://r2.example.com",
				"FLEET_ARTIFACTS_S3_BUCKET":            "ar-imms-artifacts",
				"FLEET_ARTIFACTS_S3_ACCESS_KEY_ID":     "test-access-key",
				"FLEET_ARTIFACTS_S3_SECRET_ACCESS_KEY": "test-secret-key",
			},
			errContains: "invalid artifacts endpoint URL",
		},
		{
			name: "malformed public endpoint url",
			env: map[string]string{
				"FLEET_ARTIFACTS_S3_ENDPOINT":          "https://account.r2.cloudflarestorage.com",
				"FLEET_ARTIFACTS_PUBLIC_ENDPOINT":      "not-a-url",
				"FLEET_ARTIFACTS_S3_BUCKET":            "ar-imms-artifacts",
				"FLEET_ARTIFACTS_S3_ACCESS_KEY_ID":     "test-access-key",
				"FLEET_ARTIFACTS_S3_SECRET_ACCESS_KEY": "test-secret-key",
			},
			errContains: "invalid artifacts endpoint URL",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadArtifactsConfig(newTestEnvReader(t, tc.env))
			if err == nil {
				t.Fatalf("expected error for case %q, got nil", tc.name)
			}
			if tc.errContains != "" && !strings.Contains(err.Error(), tc.errContains) {
				t.Fatalf("expected error containing %q, got %q", tc.errContains, err.Error())
			}
		})
	}
}

func TestLoadArtifactsConfigValidFullConfig(t *testing.T) {
	values := map[string]string{
		"FLEET_ARTIFACTS_S3_ENDPOINT":          "https://account-id.r2.cloudflarestorage.com",
		"FLEET_ARTIFACTS_PUBLIC_ENDPOINT":      "https://artifacts.example.com",
		"FLEET_ARTIFACTS_S3_REGION":            "auto",
		"FLEET_ARTIFACTS_S3_BUCKET":            "ar-imms-artifacts",
		"FLEET_ARTIFACTS_S3_USE_PATH_STYLE":    "false",
		"FLEET_ARTIFACTS_S3_ACCESS_KEY_ID":     "r2-access-key",
		"FLEET_ARTIFACTS_S3_SECRET_ACCESS_KEY": "r2-secret-key",
		"FLEET_ARTIFACTS_PRESIGN_TTL":          "30m",
		"FLEET_PACKAGE_RELEASES_FILE":          "/etc/fleet/releases.json",
	}
	cfg, err := loadArtifactsConfig(newTestEnvReader(t, values))
	if err != nil {
		t.Fatalf("loadArtifactsConfig() failed: %v", err)
	}
	if !cfg.Enabled() {
		t.Fatalf("expected ArtifactsConfig to be enabled")
	}
	if cfg.S3Endpoint != "https://account-id.r2.cloudflarestorage.com" ||
		cfg.PublicEndpoint != "https://artifacts.example.com" ||
		cfg.S3Region != "auto" ||
		cfg.S3Bucket != "ar-imms-artifacts" ||
		cfg.S3UsePathStyle ||
		cfg.S3AccessKeyID != "r2-access-key" ||
		cfg.S3SecretAccessKey != "r2-secret-key" ||
		cfg.PresignTTL != 30*time.Minute ||
		cfg.PackageReleasesFile != "/etc/fleet/releases.json" {
		t.Fatalf("unexpected parsed ArtifactsConfig: %+v", cfg)
	}
}
