package config

import (
	"fmt"
	"net"
	"strconv"

	"github.com/AR-IMMS/fleet-manager/internal/platform/env"
)

// GRPCConfig contains settings for the private Core–Fleet gRPC listener.
type GRPCConfig struct {
	ListenAddress string `json:"listen_address" yaml:"listen_address"`
}

func loadGRPCConfig(reader env.Reader) (GRPCConfig, error) {
	listenAddress, err := reader.Setting(
		"FLEET_GRPC_LISTEN_ADDRESS",
		"127.0.0.1:18083",
	)
	if err != nil {
		return GRPCConfig{}, err
	}
	cfg := GRPCConfig{ListenAddress: listenAddress}
	if err := cfg.Validate(); err != nil {
		return GRPCConfig{}, err
	}
	return cfg, nil
}

// Validate checks host:port syntax and TCP port bounds.
func (c GRPCConfig) Validate() error {
	_, port, err := net.SplitHostPort(c.ListenAddress)
	if err != nil {
		return fmt.Errorf("invalid gRPC listen address")
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 0 || portNumber > 65535 {
		return fmt.Errorf("gRPC port must be between 0 and 65535")
	}
	return nil
}
