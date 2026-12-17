package config

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/platform/env"
)

const (
	defaultNATSStreamReplicas = 1
	maxNATSStreamReplicas     = 5
)

// NATSConfig holds NATS Core and JetStream connection settings.
// When URL is empty, Fleet runs in standalone single-replica mode without NATS.
type NATSConfig struct {
	URL            string        `json:"-" yaml:"-"`
	ConnectTimeout time.Duration `json:"connect_timeout" yaml:"connect_timeout"`
	RequestTimeout time.Duration `json:"request_timeout" yaml:"request_timeout"`
	StreamReplicas int           `json:"stream_replicas" yaml:"stream_replicas"`
}

func loadNATSConfig(reader env.Reader) (NATSConfig, error) {
	var cfg NATSConfig
	cfg.URL = strings.TrimSpace(reader.Optional("FLEET_NATS_URL"))
	var err error
	cfg.ConnectTimeout, err = reader.Duration("FLEET_NATS_CONNECT_TIMEOUT", "5s")
	if err != nil {
		return NATSConfig{}, err
	}
	cfg.RequestTimeout, err = reader.Duration("FLEET_NATS_REQUEST_TIMEOUT", "5s")
	if err != nil {
		return NATSConfig{}, err
	}
	replicasRaw, err := reader.Setting("FLEET_NATS_STREAM_REPLICAS", strconv.Itoa(defaultNATSStreamReplicas))
	if err != nil {
		return NATSConfig{}, err
	}
	cfg.StreamReplicas, err = strconv.Atoi(replicasRaw)
	if err != nil {
		return NATSConfig{}, fmt.Errorf("FLEET_NATS_STREAM_REPLICAS must be an integer")
	}
	if cfg.StreamReplicas < 1 || cfg.StreamReplicas > maxNATSStreamReplicas {
		return NATSConfig{}, fmt.Errorf("FLEET_NATS_STREAM_REPLICAS must be between 1 and %d", maxNATSStreamReplicas)
	}
	if err := cfg.Validate(); err != nil {
		return NATSConfig{}, err
	}
	return cfg, nil
}

// Validate checks NATS URL syntax (when set), positive timeout bounds, and stream replica count.
func (c NATSConfig) Validate() error {
	if c.ConnectTimeout <= 0 {
		return fmt.Errorf("NATS connect timeout must be positive")
	}
	if c.RequestTimeout <= 0 {
		return fmt.Errorf("NATS request timeout must be positive")
	}
	replicas := c.StreamReplicas
	if replicas == 0 {
		replicas = defaultNATSStreamReplicas
	}
	if replicas < 1 || replicas > maxNATSStreamReplicas {
		return fmt.Errorf("FLEET_NATS_STREAM_REPLICAS must be between 1 and %d", maxNATSStreamReplicas)
	}
	if c.URL == "" {
		return nil
	}
	for _, raw := range strings.Split(c.URL, ",") {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return fmt.Errorf("FLEET_NATS_URL must be a valid nats:// or tls:// URL")
		}
		u, err := url.Parse(raw)
		if err != nil || (!strings.EqualFold(u.Scheme, "nats") && !strings.EqualFold(u.Scheme, "tls")) || u.Hostname() == "" {
			return fmt.Errorf("FLEET_NATS_URL must be a valid nats:// or tls:// URL")
		}
	}
	return nil
}
