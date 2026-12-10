// Package bootstrap provisions simulated Agents through standard Core REST
// and Fleet mTLS/HTTP enrollment interfaces without backdoors.
package bootstrap

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"

	"github.com/AR-IMMS/fleet-manager/cmd/fleet-sim/internal/profile"
)

// EnrolledNode holds the real Fleet-issued identity and credentials for one simulated Agent.
type EnrolledNode struct {
	AgentID           string
	NodeID            string
	InvitationID      string
	AssociationID     string
	OpAMPCredentialID string
	OpAMPToken        string
	OpAMPEndpoint     string
	OTLPCredentialID  string
	OTLPToken         string
	Profile           profile.AgentProfile
}

// Bootstrapper enrolls simulated Agents and cleans them up on teardown.
type Bootstrapper interface {
	BootstrapNode(ctx context.Context, p profile.AgentProfile, explicitNodeID string) (EnrolledNode, error)
	CleanupNode(ctx context.Context, node EnrolledNode) error
}

// ConfigDeployer creates immutable Config Revisions and triggers Bulk Deployments
// through the Core Backend REST API.
type ConfigDeployer interface {
	CreateRevision(ctx context.Context, rawYAML string, description string) (string, error)
	CreateBulkDeployment(ctx context.Context, revisionID string, agentIDs []string, forceOverride bool) (string, error)
}

// BuildTLSConfig constructs a TLS client config honoring an optional custom CA
// bundle or explicit dev insecure skip-verify flag.
func BuildTLSConfig(caFile string, insecure bool) (*tls.Config, error) {
	cfg := &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: insecure, //nolint:gosec // Explicitly requested for dev self-signed testing.
	}
	if caFile != "" {
		pemBytes, err := os.ReadFile(caFile) //nolint:gosec // Operator-supplied CA path from CLI flag.
		if err != nil {
			return nil, fmt.Errorf("read fleet CA file %q: %w", caFile, err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pemBytes) {
			return nil, fmt.Errorf("parse fleet CA PEM %q: no certificates found", caFile)
		}
		cfg.RootCAs = pool
	}
	return cfg, nil
}
