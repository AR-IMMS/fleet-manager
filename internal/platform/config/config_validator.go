package config

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/platform/env"
)

const (
	defaultValidatorTimeout        = "10s"
	maxValidatorTimeout            = 60 * time.Second
	defaultConfigMaxYAMLBytes      = 262144
	minConfigMaxYAMLBytes          = 1024
	maxConfigMaxYAMLBytes          = 1048576
	defaultValidatorMaxConcurrency = 4
	maxValidatorMaxConcurrency     = 32
)

// ValidatorConfig configures offline native OpenTelemetry Collector validation.
//
// BinaryPath defaults to "" so existing startup/G01 tests without the Collector
// binary continue to boot; configuration validation RPCs fail closed until set.
type ValidatorConfig struct {
	BinaryPath     string        `json:"binary_path" yaml:"binary_path"`
	Timeout        time.Duration `json:"timeout" yaml:"timeout"`
	MaxYAMLBytes   int           `json:"max_yaml_bytes" yaml:"max_yaml_bytes"`
	MaxConcurrency int           `json:"max_concurrency" yaml:"max_concurrency"`
}

// Enabled reports whether a native Collector validator binary path is configured.
func (c ValidatorConfig) Enabled() bool {
	return c.BinaryPath != ""
}

func loadValidatorConfig(reader env.Reader) (ValidatorConfig, error) {
	var cfg ValidatorConfig

	if rawPath, exists := reader.Lookup("FLEET_OTELCOL_VALIDATOR_BIN"); exists {
		trimmed := strings.TrimSpace(rawPath)
		if trimmed == "" {
			return ValidatorConfig{}, fmt.Errorf("FLEET_OTELCOL_VALIDATOR_BIN must not be empty when set")
		}
		cfg.BinaryPath = trimmed
	}

	var err error
	cfg.Timeout, err = reader.Duration("FLEET_OTELCOL_VALIDATOR_TIMEOUT", defaultValidatorTimeout)
	if err != nil {
		return ValidatorConfig{}, err
	}

	rawMaxBytes, err := reader.Setting("FLEET_CONFIG_MAX_YAML_BYTES", strconv.Itoa(defaultConfigMaxYAMLBytes))
	if err != nil {
		return ValidatorConfig{}, err
	}
	cfg.MaxYAMLBytes, err = strconv.Atoi(rawMaxBytes)
	if err != nil {
		return ValidatorConfig{}, fmt.Errorf("FLEET_CONFIG_MAX_YAML_BYTES must be an integer")
	}

	rawConcurrency, err := reader.Setting("FLEET_OTELCOL_VALIDATOR_MAX_CONCURRENCY", strconv.Itoa(defaultValidatorMaxConcurrency))
	if err != nil {
		return ValidatorConfig{}, err
	}
	cfg.MaxConcurrency, err = strconv.Atoi(rawConcurrency)
	if err != nil {
		return ValidatorConfig{}, fmt.Errorf("FLEET_OTELCOL_VALIDATOR_MAX_CONCURRENCY must be an integer")
	}

	if err := cfg.Validate(); err != nil {
		return ValidatorConfig{}, err
	}
	return cfg, nil
}

// Validate checks native validator bounds without executing the binary at startup.
func (c ValidatorConfig) Validate() error {
	if strings.ContainsRune(c.BinaryPath, '\x00') || strings.TrimSpace(c.BinaryPath) != c.BinaryPath {
		return fmt.Errorf("validator binary path must not contain surrounding whitespace or null bytes")
	}
	if c.Timeout <= 0 || c.Timeout > maxValidatorTimeout {
		return fmt.Errorf("validator timeout must be between 1ms and %s", maxValidatorTimeout)
	}
	if c.MaxYAMLBytes < minConfigMaxYAMLBytes || c.MaxYAMLBytes > maxConfigMaxYAMLBytes {
		return fmt.Errorf("config max YAML bytes must be between %d and %d", minConfigMaxYAMLBytes, maxConfigMaxYAMLBytes)
	}
	if c.MaxConcurrency < 1 || c.MaxConcurrency > maxValidatorMaxConcurrency {
		return fmt.Errorf("validator max concurrency must be between 1 and %d", maxValidatorMaxConcurrency)
	}
	return nil
}
