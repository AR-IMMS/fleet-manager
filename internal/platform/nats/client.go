package nats

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	StreamEvents                    = "FLEET_EVENTS"
	SubjectEnrollmentCompleted      = "fleet.enrollment.completed"
	SubjectAgentRevoked             = "fleet.agent.revoked"
	SubjectAgentUninstalled         = "fleet.agent.uninstalled"
	SubjectOTLPCredentialRotated    = "fleet.otlp.credential_rotated"
	SubjectAgentHardwareUpdated     = "fleet.agent.hardware_updated"
	SubjectAgentDiscoveryUpdated    = "fleet.agent.discovery_updated"
	SubjectAgentConnectivityChanged = "fleet.agent.connectivity_changed"
	SubjectAgentAssignmentUpdated   = "fleet.agent.assignment_updated"
	SubjectInvitationChanged        = "fleet.invitation.changed"
	SubjectAgentStale               = "fleet.agent.stale"
	SubjectDeploymentUpdated        = "fleet.deployment.updated"
	SubjectOperationUpdated         = "fleet.operation.updated"
	SubjectAuditEventPrefix         = "fleet.audit."
	SubjectAuditEventWild           = "fleet.audit.>"
	StreamCommands                  = "FLEET_COMMANDS"
	SubjectRolloutReconcilePrefix   = "fleet.rollout.reconcile."
	SubjectRolloutReconcileWild     = "fleet.rollout.reconcile.>"
	BucketAgentRoutes               = "FLEET_AGENT_ROUTES"
	AgentRoutesTTL                  = 5 * time.Minute
)

// ConnCommandSubject returns the legacy per-agent NATS Core subject used to route
// ephemeral live OpAMP commands.
func ConnCommandSubject(agentID string) string {
	return "fleet.conn." + agentID + ".cmd"
}

// ReplicaCommandSubject returns the replica-sharded NATS Core subject handled by a
// single subscription per fleet-manager replica.
func ReplicaCommandSubject(replicaID string) string {
	return "fleet.replica." + replicaID + ".cmd"
}

// Options configures the Fleet NATS connection and startup stream reconciliation.
type Options struct {
	URL            string
	Name           string
	ConnectTimeout time.Duration
	StreamReplicas int
}

// Client manages the NATS connection and JetStream context for Fleet Manager.
type Client struct {
	conn           *nats.Conn
	js             jetstream.JetStream
	streamReplicas int
}

// Connect establishes a NATS connection and ensures Fleet JetStream streams exist.
func Connect(ctx context.Context, opts Options) (*Client, error) {
	if ctx == nil {
		return nil, errors.New("NATS connect context is required")
	}
	if strings.TrimSpace(opts.URL) == "" {
		return nil, errors.New("NATS URL is required")
	}
	connectTimeout := opts.ConnectTimeout
	if connectTimeout <= 0 {
		connectTimeout = 5 * time.Second
	}
	clientName := opts.Name
	if clientName == "" {
		clientName = "fleet-manager"
	}
	replicas := opts.StreamReplicas
	if replicas <= 0 {
		replicas = 1
	}

	conn, err := nats.Connect(
		opts.URL,
		nats.Name(clientName),
		nats.Timeout(connectTimeout),
		nats.MaxReconnects(-1),
		nats.ReconnectWait(time.Second),
	)
	if err != nil {
		return nil, fmt.Errorf("connect NATS: %w", err)
	}
	js, err := jetstream.New(conn)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("initialize JetStream: %w", err)
	}
	c := &Client{conn: conn, js: js, streamReplicas: replicas}
	if err := c.EnsureStreams(ctx); err != nil {
		conn.Close()
		return nil, err
	}
	return c, nil
}

// StreamReplicas returns the configured JetStream stream/KV replica count.
func (c *Client) StreamReplicas() int {
	if c == nil || c.streamReplicas <= 0 {
		return 1
	}
	return c.streamReplicas
}

// EnsureStreams creates or reconciles FLEET_EVENTS and FLEET_COMMANDS streams.
func (c *Client) EnsureStreams(ctx context.Context) error {
	if c == nil || c.js == nil {
		return errors.New("JetStream client is not initialized")
	}
	replicas := c.StreamReplicas()
	if _, err := c.js.CreateOrUpdateStream(ctx, jetstream.StreamConfig{
		Name:       StreamEvents,
		Subjects:   []string{SubjectEnrollmentCompleted, SubjectAgentRevoked, SubjectAgentUninstalled, SubjectOTLPCredentialRotated, SubjectAgentHardwareUpdated, SubjectAgentDiscoveryUpdated, SubjectAgentConnectivityChanged, SubjectAgentAssignmentUpdated, SubjectInvitationChanged, SubjectAgentStale, SubjectDeploymentUpdated, SubjectOperationUpdated, SubjectAuditEventWild},
		Retention:  jetstream.LimitsPolicy,
		Duplicates: 2 * time.Minute,
		MaxAge:     7 * 24 * time.Hour,
		MaxBytes:   256 * 1024 * 1024,
		Storage:    jetstream.FileStorage,
		Replicas:   replicas,
	}); err != nil {
		return fmt.Errorf("ensure stream %s: %w", StreamEvents, err)
	}
	if _, err := c.js.CreateOrUpdateStream(ctx, jetstream.StreamConfig{
		Name:       StreamCommands,
		Subjects:   []string{SubjectRolloutReconcileWild},
		Retention:  jetstream.WorkQueuePolicy,
		Duplicates: 2 * time.Minute,
		MaxAge:     24 * time.Hour,
		MaxBytes:   256 * 1024 * 1024,
		Storage:    jetstream.FileStorage,
		Replicas:   replicas,
	}); err != nil {
		return fmt.Errorf("ensure stream %s: %w", StreamCommands, err)
	}
	return nil
}

// EnsureAgentRoutesBucket creates or opens the JetStream KV bucket mapping
// active agent_id -> owning fleet-manager replica_id for sharded command routing.
func (c *Client) EnsureAgentRoutesBucket(ctx context.Context) (jetstream.KeyValue, error) {
	if c == nil || c.js == nil {
		return nil, errors.New("JetStream client is not initialized")
	}
	kv, err := c.js.KeyValue(ctx, BucketAgentRoutes)
	if err == nil {
		return kv, nil
	}
	kv, err = c.js.CreateOrUpdateKeyValue(ctx, jetstream.KeyValueConfig{
		Bucket:   BucketAgentRoutes,
		TTL:      AgentRoutesTTL,
		Storage:  jetstream.MemoryStorage,
		Replicas: c.StreamReplicas(),
	})
	if err != nil {
		return nil, fmt.Errorf("ensure KV bucket %s: %w", BucketAgentRoutes, err)
	}
	return kv, nil
}

// Conn returns the underlying NATS Core connection.
func (c *Client) Conn() *nats.Conn {
	if c == nil {
		return nil
	}
	return c.conn
}

// JetStream returns the JetStream management and publish/consume handle.
func (c *Client) JetStream() jetstream.JetStream {
	if c == nil {
		return nil
	}
	return c.js
}

// Ping verifies NATS Core connectivity and JetStream responsiveness.
func (c *Client) Ping(ctx context.Context) error {
	if c == nil || c.conn == nil || c.js == nil {
		return errors.New("NATS client is unavailable")
	}
	if !c.conn.IsConnected() {
		return errors.New("NATS connection is not active")
	}
	if _, err := c.js.AccountInfo(ctx); err != nil {
		return fmt.Errorf("JetStream health check: %w", err)
	}
	return nil
}

// Close drains in-flight subscriptions up to ctx deadline before closing.
func (c *Client) Close(ctx context.Context) error {
	if c == nil || c.conn == nil {
		return nil
	}
	done := make(chan error, 1)
	go func() {
		done <- c.conn.Drain()
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		c.conn.Close()
		return ctx.Err()
	}
}
