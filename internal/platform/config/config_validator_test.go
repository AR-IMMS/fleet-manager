package config

import (
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/platform/env"
)

func TestLoadValidatorConfigDefaults(t *testing.T) {
	reader, err := env.NewReader(func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatalf("NewReader() failed: %v", err)
	}
	cfg, err := loadValidatorConfig(reader)
	if err != nil {
		t.Fatalf("loadValidatorConfig() failed: %v", err)
	}
	if cfg.BinaryPath != "" || cfg.Enabled() {
		t.Fatalf("expected empty disabled default BinaryPath, got %q", cfg.BinaryPath)
	}
	if cfg.Timeout != 10*time.Second {
		t.Fatalf("expected 10s default timeout, got %s", cfg.Timeout)
	}
	if cfg.MaxYAMLBytes != 262144 {
		t.Fatalf("expected 262144 default MaxYAMLBytes, got %d", cfg.MaxYAMLBytes)
	}
	if cfg.MaxConcurrency != 4 {
		t.Fatalf("expected 4 default MaxConcurrency, got %d", cfg.MaxConcurrency)
	}
}

func TestLoadValidatorConfigRejectsInvalidSettings(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
	}{
		{name: "empty binary path when explicitly set", env: map[string]string{"FLEET_OTELCOL_VALIDATOR_BIN": "   "}},
		{name: "null byte binary path", env: map[string]string{"FLEET_OTELCOL_VALIDATOR_BIN": "/bin/otel\x00col"}},
		{name: "timeout zero", env: map[string]string{"FLEET_OTELCOL_VALIDATOR_TIMEOUT": "0s"}},
		{name: "timeout too large", env: map[string]string{"FLEET_OTELCOL_VALIDATOR_TIMEOUT": "120s"}},
		{name: "yaml limit too small", env: map[string]string{"FLEET_CONFIG_MAX_YAML_BYTES": "512"}},
		{name: "yaml limit non integer", env: map[string]string{"FLEET_CONFIG_MAX_YAML_BYTES": "abc"}},
		{name: "concurrency out of range", env: map[string]string{"FLEET_OTELCOL_VALIDATOR_MAX_CONCURRENCY": "64"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reader, err := env.NewReader(func(k string) (string, bool) {
				v, ok := tc.env[k]
				return v, ok
			})
			if err != nil {
				t.Fatalf("NewReader() failed: %v", err)
			}
			if _, err := loadValidatorConfig(reader); err == nil {
				t.Fatalf("expected error for case %q", tc.name)
			}
		})
	}
}

func TestLoadValidatorConfigAcceptsExplicitPath(t *testing.T) {
	values := map[string]string{
		"FLEET_OTELCOL_VALIDATOR_BIN":             " /usr/local/bin/ar-imms-otelcol ",
		"FLEET_OTELCOL_VALIDATOR_TIMEOUT":         "15s",
		"FLEET_CONFIG_MAX_YAML_BYTES":             "65536",
		"FLEET_OTELCOL_VALIDATOR_MAX_CONCURRENCY": "8",
	}
	reader, err := env.NewReader(func(k string) (string, bool) {
		v, ok := values[k]
		return v, ok
	})
	if err != nil {
		t.Fatalf("NewReader() failed: %v", err)
	}
	cfg, err := loadValidatorConfig(reader)
	if err != nil {
		t.Fatalf("loadValidatorConfig() failed: %v", err)
	}
	if !cfg.Enabled() || cfg.BinaryPath != "/usr/local/bin/ar-imms-otelcol" {
		t.Fatalf("unexpected BinaryPath: %q", cfg.BinaryPath)
	}
	if cfg.Timeout != 15*time.Second || cfg.MaxYAMLBytes != 65536 || cfg.MaxConcurrency != 8 {
		t.Fatalf("unexpected parsed config: %+v", cfg)
	}
}
