package config

import (
	"fmt"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/platform/env"
)

// Config contains runtime settings.
//
// JSON and YAML use the same field names. Struct tags define serialization names;
// they do not load environment variables or validate configuration.
//
// Duration values use Go's time.Duration representation. Human-readable strings
// such as "5s" require explicit parsing, as performed by LoadConfig.
type Config struct {
	NATS                NATSConfig `json:"-" yaml:"-"`
	OpAMPConfig         `yaml:",inline"`
	ShutdownTimeout     time.Duration    `json:"shutdown_timeout" yaml:"shutdown_timeout"`
	StaleAgentThreshold time.Duration    `json:"stale_agent_threshold" yaml:"stale_agent_threshold"`
	StaleSweepInterval  time.Duration    `json:"stale_sweep_interval" yaml:"stale_sweep_interval"`
	Mongo               MongoConfig      `json:"-" yaml:"-"`
	Logging             LoggingConfig    `json:"-" yaml:"-"`
	HTTP                HTTPConfig       `json:"http" yaml:"http"`
	GRPC                GRPCConfig       `json:"grpc" yaml:"grpc"`
	Enrollment          EnrollmentConfig `json:"enrollment" yaml:"enrollment"`
	Validator           ValidatorConfig  `json:"validator" yaml:"validator"`
	Artifacts           ArtifactsConfig  `json:"artifacts" yaml:"artifacts"`
}

// LookupEnv is the environment lookup accepted by the configuration loader.
type LookupEnv = env.LookupEnv

// LoadConfig reads and validates runtime settings.
//
// Unset variables receive defaults. Explicitly empty variables are rejected,
// preventing deployment mistakes from silently falling back to defaults.
func LoadConfig(lookup env.LookupEnv) (Config, error) {
	env, err := env.NewReader(lookup)
	if err != nil {
		return Config{}, err
	}

	var cfg Config

	cfg.OpAMPConfig, err = loadOpAMPConfig(env)
	if err != nil {
		return Config{}, err
	}

	cfg.ShutdownTimeout, err = env.Duration(
		"FLEET_SHUTDOWN_TIMEOUT", "10s",
	)
	if err != nil {
		return Config{}, err
	}
	cfg.StaleAgentThreshold, err = env.Duration(
		"FLEET_STALE_AGENT_THRESHOLD", "24h",
	)
	if err != nil {
		return Config{}, err
	}
	cfg.StaleSweepInterval, err = env.Duration(
		"FLEET_STALE_SWEEP_INTERVAL", "5m",
	)
	if err != nil {
		return Config{}, err
	}

	cfg.Mongo, err = loadMongoConfig(env)
	if err != nil {
		return Config{}, err
	}

	cfg.Logging, err = loadLoggingConfig(env)
	if err != nil {
		return Config{}, err
	}

	cfg.HTTP, err = loadHTTPConfig(env)
	if err != nil {
		return Config{}, err
	}
	cfg.GRPC, err = loadGRPCConfig(env)
	if err != nil {
		return Config{}, err
	}
	cfg.Enrollment, err = loadEnrollmentConfig(env)
	if err != nil {
		return Config{}, err
	}

	cfg.NATS, err = loadNATSConfig(env)
	if err != nil {
		return Config{}, err
	}
	cfg.Validator, err = loadValidatorConfig(env)
	if err != nil {
		return Config{}, err
	}
	cfg.Artifacts, err = loadArtifactsConfig(env)
	if err != nil {
		return Config{}, err
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}

	return cfg, nil
}

// Validate checks settings before any listener or background worker starts.
//
// Plaintext is permitted only on an explicit loopback IP. Hostnames are not
// resolved here because their resolution can change between validation and bind.
func (c Config) Validate() error {
	if err := c.NATS.Validate(); err != nil {
		return err
	}
	if err := c.OpAMPConfig.Validate(); err != nil {
		return err
	}

	if c.ShutdownTimeout <= 0 {
		return fmt.Errorf("shutdown timeout must be positive")
	}
	if c.StaleAgentThreshold <= 0 {
		return fmt.Errorf("stale agent threshold must be positive")
	}
	if c.StaleSweepInterval <= 0 {
		return fmt.Errorf("stale sweep interval must be positive")
	}

	if err := c.Mongo.Validate(); err != nil {
		return err
	}

	if err := c.Logging.Validate(); err != nil {
		return err
	}
	if err := c.HTTP.Validate(); err != nil {
		return err
	}
	if err := c.GRPC.Validate(); err != nil {
		return err
	}
	if err := c.Enrollment.Validate(); err != nil {
		return err
	}
	if err := c.Validator.Validate(); err != nil {
		return err
	}
	if err := c.Artifacts.Validate(); err != nil {
		return err
	}
	if c.Enrollment.Enabled && (c.HTTP.TLSCertFile == "" || c.HTTP.TLSKeyFile == "" || c.HTTP.ClientCAFile == "") {
		return fmt.Errorf("enrollment requires HTTPS and a dedicated Core client CA")
	}
	if c.Enrollment.Enabled && (!c.Enabled || c.TLSCertFile == "" || c.TLSKeyFile == "") {
		return fmt.Errorf("enrollment requires the OpAMP listener to be enabled with TLS")
	}

	return nil
}
