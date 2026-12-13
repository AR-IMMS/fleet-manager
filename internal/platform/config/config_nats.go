package config

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/platform/env"
)

// NATSConfig holds NATS Core and JetStream connection settings.
// When URL is empty, Fleet runs in standalone single-replica mode without NATS.
type NATSConfig struct {
	URL            string        `json:"-" yaml:"-"`
	ConnectTimeout time.Duration `json:"connect_timeout" yaml:"connect_timeout"`
	RequestTimeout time.Duration `json:"request_timeout" yaml:"request_timeout"`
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
	if err := cfg.Validate(); err != nil {
		return NATSConfig{}, err
	}
	return cfg, nil
}

// Validate checks NATS URL syntax (when set) and positive timeout bounds.
func (c NATSConfig) Validate() error {
	if c.ConnectTimeout <= 0 {
		return fmt.Errorf("NATS connect timeout must be positive")
	}
	if c.RequestTimeout <= 0 {
		return fmt.Errorf("NATS request timeout must be positive")
	}
	if c.URL == "" {
		return nil
	}
	u, err := url.Parse(c.URL)
	if err != nil || (!strings.EqualFold(u.Scheme, "nats") && !strings.EqualFold(u.Scheme, "tls")) || u.Hostname() == "" {
		return fmt.Errorf("FLEET_NATS_URL must be a valid nats:// or tls:// URL")
	}
	return nil
}
