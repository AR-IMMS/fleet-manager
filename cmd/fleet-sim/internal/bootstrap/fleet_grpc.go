package bootstrap

import (
	"context"
	"crypto/tls"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/AR-IMMS/fleet-manager/cmd/fleet-sim/internal/profile"
	fleetv1 "github.com/AR-IMMS/fleet-manager/internal/gen/fleet/v1"
	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
)

// FleetGRPCBootstrapper creates invitations directly via Fleet mTLS gRPC
// (bypassing Core Asset Topology) and exchanges them via Fleet public HTTP.
type FleetGRPCBootstrapper struct {
	conn         *grpc.ClientConn
	client       fleetv1.FleetServiceClient
	fleetHTTPURL string
	fleetClient  *http.Client
	logger       *slog.Logger
}

// NewFleetGRPCBootstrapper dials FleetService using mTLS client credentials.
func NewFleetGRPCBootstrapper(
	grpcAddr string,
	clientCertFile string,
	clientKeyFile string,
	caFile string,
	insecureTLS bool,
	fleetHTTPURL string,
	fleetClient *http.Client,
	logger *slog.Logger,
) (*FleetGRPCBootstrapper, error) {
	if strings.TrimSpace(grpcAddr) == "" {
		return nil, fmt.Errorf("fleet gRPC address is required for fleet-grpc bootstrap mode")
	}
	if strings.TrimSpace(fleetHTTPURL) == "" {
		return nil, fmt.Errorf("fleet HTTP URL is required")
	}
	if fleetClient == nil {
		fleetClient = http.DefaultClient
	}
	if logger == nil {
		logger = slog.Default()
	}

	var dialOpt grpc.DialOption
	if clientCertFile != "" || clientKeyFile != "" {
		if clientCertFile == "" || clientKeyFile == "" {
			return nil, fmt.Errorf("both --fleet-grpc-cert and --fleet-grpc-key must be set")
		}
		cert, err := tls.LoadX509KeyPair(clientCertFile, clientKeyFile)
		if err != nil {
			return nil, fmt.Errorf("load Fleet gRPC client keypair: %w", err)
		}
		tlsCfg, err := BuildTLSConfig(caFile, insecureTLS)
		if err != nil {
			return nil, err
		}
		tlsCfg.Certificates = []tls.Certificate{cert}
		dialOpt = grpc.WithTransportCredentials(credentials.NewTLS(tlsCfg))
	} else if caFile != "" || !insecureTLS {
		tlsCfg, err := BuildTLSConfig(caFile, insecureTLS)
		if err != nil {
			return nil, err
		}
		dialOpt = grpc.WithTransportCredentials(credentials.NewTLS(tlsCfg))
	} else {
		dialOpt = grpc.WithTransportCredentials(insecure.NewCredentials())
	}

	conn, err := grpc.NewClient(grpcAddr, dialOpt)
	if err != nil {
		return nil, fmt.Errorf("dial Fleet gRPC %s: %w", grpcAddr, err)
	}
	return &FleetGRPCBootstrapper{
		conn:         conn,
		client:       fleetv1.NewFleetServiceClient(conn),
		fleetHTTPURL: strings.TrimRight(fleetHTTPURL, "/"),
		fleetClient:  fleetClient,
		logger:       logger,
	}, nil
}

// Close closes the underlying gRPC connection.
func (b *FleetGRPCBootstrapper) Close() error {
	if b.conn != nil {
		return b.conn.Close()
	}
	return nil
}

// BootstrapNode requests an invitation directly on FleetService and exchanges it.
func (b *FleetGRPCBootstrapper) BootstrapNode(ctx context.Context, p profile.AgentProfile, explicitNodeID string) (EnrolledNode, error) {
	nodeID := strings.TrimSpace(explicitNodeID)
	if nodeID == "" {
		nodeID = uuid.NewString()
	}

	resp, err := b.client.CreateInvitation(ctx, &fleetv1.CreateInvitationRequest{
		OperationId:    uuid.NewString(),
		NodeId:         nodeID,
		ActorId:        "fleet-sim",
		IdempotencyKey: uuid.NewString(),
	})
	if err != nil {
		return EnrolledNode{}, fmt.Errorf("FleetService/CreateInvitation for node %s: %w", nodeID, err)
	}

	agentID := uuid.NewString()
	exchanged, err := ExchangeInvitation(ctx, b.fleetClient, b.fleetHTTPURL, agentID, resp.GetInvitationToken())
	if err != nil {
		return EnrolledNode{}, fmt.Errorf("exchange Fleet invitation for node %s: %w", nodeID, err)
	}

	node := EnrolledNode{
		AgentID:           exchanged.AgentID,
		NodeID:            exchanged.NodeID,
		InvitationID:      resp.GetInvitationId(),
		OpAMPCredentialID: exchanged.CredentialID,
		OpAMPToken:        exchanged.Credential,
		OpAMPEndpoint:     exchanged.OpAMPEndpoint,
		Profile:           p,
	}
	if exchanged.OTLPCredential != nil {
		node.OTLPCredentialID = exchanged.OTLPCredential.ID
		node.OTLPToken = exchanged.OTLPCredential.Token
	}
	return node, nil
}

// CleanupNode is a no-op in fleet-grpc mode because Core Asset Associations are not created.
func (b *FleetGRPCBootstrapper) CleanupNode(_ context.Context, node EnrolledNode) error {
	b.logger.Info("skipping Core unlink in fleet-grpc bootstrap mode", "agent_id", node.AgentID)
	return nil
}
