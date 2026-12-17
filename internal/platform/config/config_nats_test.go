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
	if cfg.NATS.ConnectTimeout != 5*time.Second || cfg.NATS.RequestTimeout != 5*time.Second || cfg.NATS.StreamReplicas != 1 {
		t.Fatalf("unexpected default NATS config: %+v", cfg.NATS)
	}

	validCfg, err := LoadConfig(func(k string) (string, bool) {
		switch k {
		case "FLEET_NATS_URL":
			return "nats://nats-1:4222,nats://nats-2:4222,nats://nats-3:4222", true
		case "FLEET_NATS_CONNECT_TIMEOUT":
			return "3s", true
		case "FLEET_NATS_REQUEST_TIMEOUT":
			return "7s", true
		case "FLEET_NATS_STREAM_REPLICAS":
			return "3", true
		default:
			return "", false
		}
	})
	if err != nil {
		t.Fatalf("unexpected error for valid NATS config: %v", err)
	}
	if validCfg.NATS.URL != "nats://nats-1:4222,nats://nats-2:4222,nats://nats-3:4222" || validCfg.NATS.ConnectTimeout != 3*time.Second || validCfg.NATS.RequestTimeout != 7*time.Second || validCfg.NATS.StreamReplicas != 3 {
		t.Fatalf("unexpected NATS config: %+v", validCfg.NATS)
	}

	for _, badVal := range []string{"0", "6"} {
		v := badVal
		_, err = LoadConfig(func(k string) (string, bool) {
			if k == "FLEET_NATS_STREAM_REPLICAS" {
				return v, true
			}
			return "", false
		})
		if err == nil || !strings.Contains(err.Error(), "FLEET_NATS_STREAM_REPLICAS") {
			t.Fatalf("expected FLEET_NATS_STREAM_REPLICAS bounds error for %q, got %v", v, err)
		}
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
