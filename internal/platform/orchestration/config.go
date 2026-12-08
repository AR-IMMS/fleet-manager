// Package orchestration hosts native Restate definitions without owning workflow state.
package orchestration

import (
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/platform/env"
)

// Config controls the private SDK endpoint. Unsigned mode is explicitly restricted
// to loopback for local development; it must not be used on a shared network.
type Config struct {
	EnrollmentIngressURL  string
	EnrollmentEventKey    string
	IngressURL            string
	IngressAuthKey        string
	Enabled               bool
	ListenAddress         string
	IdentityKeys          []string
	AllowUnsignedRequests bool
	ShutdownTimeout       time.Duration
}

// LoadConfig reads the Restate endpoint settings without opening resources.
func LoadConfig(reader env.Reader) (Config, error) {
	var c Config
	c.EnrollmentIngressURL = reader.Optional("RESTATE_ENROLLMENT_INGRESS_URL")
	c.EnrollmentEventKey = reader.Optional("FLEET_ENROLLMENT_EVENT_KEY")
	c.IngressURL = reader.Optional("RESTATE_INGRESS_URL")
	c.IngressAuthKey = reader.Optional("RESTATE_INGRESS_AUTH_KEY")
	var err error
	for _, item := range []struct {
		key  string
		dest *bool
	}{{"RESTATE_HOST_ENABLED", &c.Enabled}, {"RESTATE_ALLOW_UNSIGNED_REQUESTS", &c.AllowUnsignedRequests}} {
		v, e := reader.Setting(item.key, "false")
		if e != nil {
			return Config{}, e
		}
		*item.dest, err = strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("%s must be a boolean", item.key)
		}
	}
	host, err := reader.Setting("RESTATE_HOST_ADDRESS", "127.0.0.1")
	if err != nil {
		return Config{}, err
	}
	port, err := reader.Setting("RESTATE_HOST_PORT", "9081")
	if err != nil {
		return Config{}, err
	}
	c.ListenAddress = net.JoinHostPort(host, port)
	if keys := reader.Optional("RESTATE_IDENTITY_KEYS"); keys != "" {
		for _, key := range strings.Split(keys, ",") {
			c.IdentityKeys = append(c.IdentityKeys, strings.TrimSpace(key))
		}
	}
	c.ShutdownTimeout, err = reader.Duration("RESTATE_SHUTDOWN_TIMEOUT", "5s")
	if err != nil {
		return Config{}, err
	}
	return c, c.Validate()
}

// Validate rejects unsafe activation before the application starts. The SDK
// performs the final cryptographic key decoding during endpoint construction.
func (c Config) Validate() error {
	if (c.EnrollmentIngressURL == "") != (c.EnrollmentEventKey == "") {
		return fmt.Errorf("enrollment publisher settings must be paired")
	}
	if c.EnrollmentEventKey != "" && (!c.Enabled || c.AllowUnsignedRequests || !regexp.MustCompile(`^[0-9a-fA-F]{64}$`).MatchString(c.EnrollmentEventKey)) {
		return fmt.Errorf("enrollment publisher requires enabled Restate and a 32-byte hex key")
	}
	if !c.Enabled {
		return nil
	}
	host, port, err := net.SplitHostPort(c.ListenAddress)
	if err != nil {
		return fmt.Errorf("invalid Restate listen address")
	}
	ip := net.ParseIP(host)
	n, e := strconv.Atoi(port)
	if ip == nil || e != nil || n < 0 || n > 65535 {
		return fmt.Errorf("invalid Restate listen address")
	}
	if c.ShutdownTimeout <= 0 {
		return fmt.Errorf("invalid Restate shutdown timeout")
	}
	if c.AllowUnsignedRequests && (!ip.IsLoopback() || len(c.IdentityKeys) != 0) {
		return fmt.Errorf("unsigned Restate requires loopback and no identity keys")
	}
	if !c.AllowUnsignedRequests && len(c.IdentityKeys) == 0 {
		return fmt.Errorf("restate identity keys required")
	}
	for _, key := range c.IdentityKeys {
		if !regexp.MustCompile(`^publickeyv1_[A-Za-z0-9]+$`).MatchString(key) {
			return fmt.Errorf("invalid Restate identity key")
		}
	}
	return nil
}
