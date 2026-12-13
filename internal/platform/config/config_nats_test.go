package config

import (
	"strings"
	"testing"
	"time"
)

func TestLoadNATSConfig_DefaultsAndValidation(t *testing.T) {
	cfg, err := LoadConfig(func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.NATS.URL != "" {
		t.Fatalf("expected empty default NATS URL, got %q", cfg.NATS.URL)
	}
	if cfg.NATS.ConnectTimeout != 5*time.Second || cfg.NATS.RequestTimeout != 5*time.Second {
		t.Fatalf("unexpected default timeouts: %+v", cfg.NATS)
	}

	validCfg, err := LoadConfig(func(k string) (string, bool) {
		switch k {
		case "FLEET_NATS_URL":
			return "nats://nats:4222", true
		case "FLEET_NATS_CONNECT_TIMEOUT":
			return "3s", true
		case "FLEET_NATS_REQUEST_TIMEOUT":
			return "7s", true
		default:
			return "", false
		}
	})
	if err != nil {
		t.Fatalf("unexpected error for valid NATS config: %v", err)
	}
	if validCfg.NATS.URL != "nats://nats:4222" || validCfg.NATS.ConnectTimeout != 3*time.Second || validCfg.NATS.RequestTimeout != 7*time.Second {
		t.Fatalf("unexpected NATS config: %+v", validCfg.NATS)
	}

	_, err = LoadConfig(func(k string) (string, bool) {
		if k == "FLEET_NATS_URL" {
			return "http://localhost:4222", true
		}
		return "", false
	})
	if err == nil || !strings.Contains(err.Error(), "FLEET_NATS_URL") {
		t.Fatalf("expected invalid scheme error, got %v", err)
	}
}
