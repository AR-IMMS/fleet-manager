package orchestration

import (
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/platform/env"
)

func TestConfigSafety(t *testing.T) {
	for _, tc := range []struct {
		name   string
		config Config
		valid  bool
	}{
		{"disabled", Config{}, true},
		{"local", Config{Enabled: true, ListenAddress: "127.0.0.1:0", AllowUnsignedRequests: true, ShutdownTimeout: time.Second}, true},
		{"unsigned public", Config{Enabled: true, ListenAddress: "0.0.0.0:9081", AllowUnsignedRequests: true, ShutdownTimeout: time.Second}, false},
		{"missing keys", Config{Enabled: true, ListenAddress: "127.0.0.1:9081", ShutdownTimeout: time.Second}, false},
		{"bad key", Config{Enabled: true, ListenAddress: "127.0.0.1:9081", IdentityKeys: []string{"bad"}, ShutdownTimeout: time.Second}, false},
		{"bad port", Config{Enabled: true, ListenAddress: "127.0.0.1:99999", AllowUnsignedRequests: true, ShutdownTimeout: time.Second}, false},
		{"bad timeout", Config{Enabled: true, ListenAddress: "127.0.0.1:9081", AllowUnsignedRequests: true}, false},
		{"hostname", Config{Enabled: true, ListenAddress: "localhost:9081", AllowUnsignedRequests: true, ShutdownTimeout: time.Second}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if (tc.config.Validate() == nil) != tc.valid {
				t.Fatal("unexpected validation outcome")
			}
		})
	}
}

func TestLoadConfigDefaultsAndInvalidValues(t *testing.T) {
	reader, _ := env.NewReader(func(string) (string, bool) { return "", false })
	cfg, err := LoadConfig(reader)
	if err != nil || cfg.Enabled || cfg.ListenAddress != "127.0.0.1:9081" {
		t.Fatalf("unexpected defaults: %v", err)
	}
	for key, value := range map[string]string{"RESTATE_HOST_ENABLED": "bad", "RESTATE_ALLOW_UNSIGNED_REQUESTS": "bad", "RESTATE_SHUTDOWN_TIMEOUT": "bad", "RESTATE_HOST_PORT": ""} {
		reader, _ := env.NewReader(func(k string) (string, bool) { return value, k == key })
		if _, err := LoadConfig(reader); err == nil {
			t.Fatalf("accepted invalid %s", key)
		}
	}
}
