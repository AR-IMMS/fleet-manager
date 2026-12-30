package nats

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	platformnats "github.com/AR-IMMS/fleet-manager/internal/platform/nats"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

type connCommandOp string

const (
	opPushConfig    connCommandOp = "PUSH_CONFIG"
	opCustomMessage connCommandOp = "CUSTOM_MESSAGE"
	opRestart       connCommandOp = "RESTART"
	opDisconnect    connCommandOp = "DISCONNECT"

	defaultRequestTimeout = 5 * time.Second
)

// RouteDirectory maps active AgentIDs to the fleet-manager replicaID holding their live socket.
type RouteDirectory interface {
	Bind(ctx context.Context, agentID domain.AgentID, replicaID string) error
	Unbind(ctx context.Context, agentID domain.AgentID, replicaID string) error
	Lookup(ctx context.Context, agentID domain.AgentID) (replicaID string, ok bool, err error)
}

// NATSKVRouteDirectory implements RouteDirectory over a NATS JetStream KeyValue bucket
// using revision-checked deletes so stale unbinds never overwrite a newer reconnect.
type NATSKVRouteDirectory struct {
	kv jetstream.KeyValue
}

// NewNATSKVRouteDirectory wraps a JetStream KeyValue bucket as a RouteDirectory.
func NewNATSKVRouteDirectory(kv jetstream.KeyValue) *NATSKVRouteDirectory {
	return &NATSKVRouteDirectory{kv: kv}
}

func (d *NATSKVRouteDirectory) Bind(ctx context.Context, agentID domain.AgentID, replicaID string) error {
	if d == nil || d.kv == nil || !agentID.Valid() || strings.TrimSpace(replicaID) == "" {
		return nil
	}
	_, err := d.kv.Put(ctx, agentID.String(), []byte(replicaID))
	return err
}

func (d *NATSKVRouteDirectory) Unbind(ctx context.Context, agentID domain.AgentID, replicaID string) error {
	if d == nil || d.kv == nil || !agentID.Valid() || strings.TrimSpace(replicaID) == "" {
		return nil
	}
	entry, err := d.kv.Get(ctx, agentID.String())
	if err != nil {
		if errors.Is(err, jetstream.ErrKeyNotFound) {
			return nil
		}
		return err
	}
	// Only delete if this replica still owns the entry (CAS via LastRevision).
	if string(entry.Value()) != replicaID {
		return nil
	}
	err = d.kv.Delete(ctx, agentID.String(), jetstream.LastRevision(entry.Revision()))
	if isCASDeleteRace(err) {
		return nil
	}
	return err
}

func isCASDeleteRace(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, jetstream.ErrKeyNotFound) || errors.Is(err, jetstream.ErrKeyExists) {
		return true
	}
	var apiErr *jetstream.APIError
	return errors.As(err, &apiErr) && apiErr.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence
}

func (d *NATSKVRouteDirectory) Lookup(ctx context.Context, agentID domain.AgentID) (string, bool, error) {
	if d == nil || d.kv == nil || !agentID.Valid() {
		return "", false, nil
	}
	entry, err := d.kv.Get(ctx, agentID.String())
	if err != nil {
		if errors.Is(err, jetstream.ErrKeyNotFound) {
			return "", false, nil
		}
		return "", false, err
	}
	owner := strings.TrimSpace(string(entry.Value()))
	if owner == "" {
		return "", false, nil
	}
	return owner, true, nil
}

type connCommandRequest struct {
	Op            connCommandOp `json:"op"`
	AgentID       string        `json:"agent_id"`
	EnrollmentID  string        `json:"enrollment_id,omitempty"`
	ConfigHash    []byte        `json:"config_hash,omitempty"`
	RawYAML       []byte        `json:"raw_yaml,omitempty"`
	Capability    string        `json:"capability,omitempty"`
	MsgType       string        `json:"msg_type,omitempty"`
	CorrelationID string        `json:"correlation_id,omitempty"`
	Data          []byte        `json:"data,omitempty"`
}

type connCommandResponse struct {
	OK            bool                        `json:"ok"`
	ErrCode       string                      `json:"err_code,omitempty"`
	ErrMsg        string                      `json:"err_msg,omitempty"`
	CustomResp    *port.CustomMessageResponse `json:"custom_resp,omitempty"`
	PrevStartNano uint64                      `json:"prev_start_nano,omitempty"`
}

// LiveConnRouter wraps a local LiveCommandRouter with either replica-sharded
// NATS KV routing (1 subscription per replica) or legacy per-agent NATS Core routing.
type LiveConnRouter struct {
	local          port.LiveCommandRouter
	binder         port.RouteHookBinder
	conn           *nats.Conn
	routes         RouteDirectory
	replicaID      string
	requestTimeout time.Duration
	logger         *slog.Logger

	mu           sync.Mutex
	replicaSub   *nats.Subscription
	subs         map[domain.AgentID]*nats.Subscription
	closed       bool
	asyncEnabled bool
	pendingOps   map[domain.AgentID]bool // true=bind, false=unbind
	opsSignal    chan struct{}
	opsCancel    context.CancelFunc
	opsDone      chan struct{}
}

var _ port.LiveCommandRouter = (*LiveConnRouter)(nil)

// NewLiveConnRouter constructs a legacy per-agent NATS Core command router.
func NewLiveConnRouter(
	local port.LiveCommandRouter,
	binder port.RouteHookBinder,
	conn *nats.Conn,
	requestTimeout time.Duration,
	logger *slog.Logger,
) *LiveConnRouter {
	if requestTimeout <= 0 {
		requestTimeout = defaultRequestTimeout
	}
	r := &LiveConnRouter{
		local:          local,
		binder:         binder,
		conn:           conn,
		requestTimeout: requestTimeout,
		logger:         logger,
		subs:           make(map[domain.AgentID]*nats.Subscription),
	}
	if binder != nil && conn != nil {
		binder.SetRouteHooks(r.onAgentBound, r.onAgentUnbound)
	}
	return r
}

// NewShardedLiveConnRouter constructs a replica-sharded command router backed by RouteDirectory.
// Each replica maintains exactly one NATS Core subscription regardless of connected agent count.
func NewShardedLiveConnRouter(
	local port.LiveCommandRouter,
	binder port.RouteHookBinder,
	conn *nats.Conn,
	routes RouteDirectory,
	replicaID string,
	requestTimeout time.Duration,
	logger *slog.Logger,
) (*LiveConnRouter, error) {
	replicaID = strings.TrimSpace(replicaID)
	if replicaID == "" {
		return nil, errors.New("sharded live conn router requires non-empty replicaID")
	}
	if routes == nil {
		return nil, errors.New("sharded live conn router requires RouteDirectory")
	}
	if requestTimeout <= 0 {
		requestTimeout = defaultRequestTimeout
	}
	r := &LiveConnRouter{
		local:          local,
		binder:         binder,
		conn:           conn,
		routes:         routes,
		replicaID:      replicaID,
		requestTimeout: requestTimeout,
		logger:         logger,
		subs:           make(map[domain.AgentID]*nats.Subscription),
	}
	if conn != nil {
		sub, err := conn.Subscribe(platformnats.ReplicaCommandSubject(replicaID), r.handleNATSMessage)
		if err != nil {
			return nil, fmt.Errorf("subscribe replica command subject: %w", err)
		}
		r.replicaSub = sub
	}
	if binder != nil {
		binder.SetRouteHooks(r.onAgentBound, r.onAgentUnbound)
	}
	return r, nil
}

// StartAsyncRouteWriter enables coalesced background Bind/Unbind writes so WebSocket
// connect/close paths never block on NATS KV latency.
func (r *LiveConnRouter) StartAsyncRouteWriter(ctx context.Context) {
	if r == nil || !r.isSharded() {
		return
	}
	r.mu.Lock()
	if r.asyncEnabled || r.closed {
		r.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	r.asyncEnabled = true
	r.pendingOps = make(map[domain.AgentID]bool)
	r.opsSignal = make(chan struct{}, 1)
	r.opsCancel = cancel
	r.opsDone = make(chan struct{})
	done := r.opsDone
	sig := r.opsSignal
	r.mu.Unlock()

	go func() {
		defer close(done)
		for {
			select {
			case <-runCtx.Done():
				return
			case <-sig:
				r.drainPendingOps(runCtx)
			}
		}
	}()
}

func (r *LiveConnRouter) drainPendingOps(ctx context.Context) {
	for {
		r.mu.Lock()
		if len(r.pendingOps) == 0 {
			r.mu.Unlock()
			return
		}
		batch := r.pendingOps
		r.pendingOps = make(map[domain.AgentID]bool)
		r.mu.Unlock()

		for id, bind := range batch {
			opCtx, cancel := context.WithTimeout(ctx, r.requestTimeout)
			if bind {
				if err := r.routes.Bind(opCtx, id, r.replicaID); err != nil && r.logger != nil {
					r.logger.Warn("bind sharded agent route failed", "agent_id", id.String(), "replica_id", r.replicaID, "error", err)
				}
			} else {
				if err := r.routes.Unbind(opCtx, id, r.replicaID); err != nil && r.logger != nil {
					r.logger.Warn("unbind sharded agent route failed", "agent_id", id.String(), "replica_id", r.replicaID, "error", err)
				}
			}
			cancel()
		}
	}
}

// RefreshLiveRoutes re-publishes KV ownership leases for all live local agents so
// entries do not expire past FLEET_AGENT_ROUTES TTL and recover after NATS restarts.
func (r *LiveConnRouter) RefreshLiveRoutes(ctx context.Context, liveIDs []domain.AgentID) int {
	if r == nil || !r.isSharded() || len(liveIDs) == 0 {
		return 0
	}
	refreshed := 0
	for _, id := range liveIDs {
		if ctx.Err() != nil {
			return refreshed
		}
		r.mu.Lock()
		closed := r.closed
		r.mu.Unlock()
		if closed {
			return refreshed
		}
		opCtx, cancel := context.WithTimeout(ctx, r.requestTimeout)
		err := r.routes.Bind(opCtx, id, r.replicaID)
		cancel()
		if err != nil {
			if r.logger != nil {
				r.logger.Warn("refresh sharded agent route failed", "agent_id", id.String(), "error", err)
			}
			continue
		}
		refreshed++
	}
	return refreshed
}

// SubscriptionCount returns the active NATS Core subscription count owned by this router.
func (r *LiveConnRouter) SubscriptionCount() int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	count := len(r.subs)
	if r.replicaSub != nil {
		count++
	}
	return count
}

func (r *LiveConnRouter) isSharded() bool {
	return r.routes != nil && r.replicaID != ""
}

func (r *LiveConnRouter) onAgentBound(agentID domain.AgentID) {
	if !agentID.Valid() {
		return
	}
	if r.isSharded() {
		r.mu.Lock()
		if r.closed {
			r.mu.Unlock()
			return
		}
		if r.asyncEnabled {
			r.pendingOps[agentID] = true
			sig := r.opsSignal
			r.mu.Unlock()
			select {
			case sig <- struct{}{}:
			default:
			}
			return
		}
		r.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), r.requestTimeout)
		defer cancel()
		if err := r.routes.Bind(ctx, agentID, r.replicaID); err != nil && r.logger != nil {
			r.logger.Warn("bind sharded agent route failed", "agent_id", agentID.String(), "replica_id", r.replicaID, "error", err)
		}
		return
	}
	if r.conn == nil {
		return
	}
	subject := platformnats.ConnCommandSubject(agentID.String())
	sub, err := r.conn.Subscribe(subject, r.handleNATSMessage)
	if err != nil {
		if r.logger != nil {
			r.logger.Warn("subscribe live conn command subject failed", "agent_id", agentID.String(), "error", err)
		}
		return
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		_ = sub.Unsubscribe()
		return
	}
	prev := r.subs[agentID]
	r.subs[agentID] = sub
	r.mu.Unlock()
	if prev != nil {
		_ = prev.Unsubscribe()
	}
}

func (r *LiveConnRouter) onAgentUnbound(agentID domain.AgentID) {
	if r.binder != nil && r.binder.HasLiveSession(agentID) {
		return
	}
	if r.isSharded() {
		r.mu.Lock()
		if r.closed {
			r.mu.Unlock()
			return
		}
		if r.asyncEnabled {
			r.pendingOps[agentID] = false
			sig := r.opsSignal
			r.mu.Unlock()
			select {
			case sig <- struct{}{}:
			default:
			}
			return
		}
		r.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), r.requestTimeout)
		defer cancel()
		if err := r.routes.Unbind(ctx, agentID, r.replicaID); err != nil && r.logger != nil {
			r.logger.Warn("unbind sharded agent route failed", "agent_id", agentID.String(), "replica_id", r.replicaID, "error", err)
		}
		return
	}
	r.mu.Lock()
	sub := r.subs[agentID]
	delete(r.subs, agentID)
	r.mu.Unlock()
	if sub != nil {
		_ = sub.Unsubscribe()
	}
}

// Close detaches route hooks, stops async route writes, and unsubscribes all NATS Core handlers.
func (r *LiveConnRouter) Close(ctx context.Context) error {
	if r == nil {
		return nil
	}
	if r.binder != nil {
		r.binder.SetRouteHooks(nil, nil)
	}
	r.mu.Lock()
	r.closed = true
	replicaSub := r.replicaSub
	r.replicaSub = nil
	subs := r.subs
	r.subs = make(map[domain.AgentID]*nats.Subscription)
	opsCancel := r.opsCancel
	opsDone := r.opsDone
	r.mu.Unlock()

	if opsCancel != nil {
		opsCancel()
		if opsDone != nil {
			select {
			case <-opsDone:
			case <-ctx.Done():
			}
		}
	}

	var errs []error
	if replicaSub != nil {
		if err := replicaSub.Unsubscribe(); err != nil && !errors.Is(err, nats.ErrConnectionClosed) {
			errs = append(errs, err)
		}
	}
	for _, sub := range subs {
		if err := sub.Unsubscribe(); err != nil && !errors.Is(err, nats.ErrConnectionClosed) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (r *LiveConnRouter) handleNATSMessage(msg *nats.Msg) {
	var req connCommandRequest
	if err := json.Unmarshal(msg.Data, &req); err != nil {
		r.reply(msg, connCommandResponse{OK: false, ErrCode: "INVALID", ErrMsg: err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), r.requestTimeout)
	defer cancel()

	resp := r.dispatchLocal(ctx, req)
	r.reply(msg, resp)
}

func (r *LiveConnRouter) dispatchLocal(ctx context.Context, req connCommandRequest) connCommandResponse {
	if r.local == nil {
		return errorResponse(port.ErrAgentOffline)
	}
	agentID, err := domain.ParseAgentID(req.AgentID)
	if err != nil {
		return connCommandResponse{OK: false, ErrCode: "INVALID", ErrMsg: err.Error()}
	}
	switch req.Op {
	case opPushConfig:
		if err := r.local.PushRemoteConfig(ctx, agentID, req.EnrollmentID, req.ConfigHash, req.RawYAML); err != nil {
			return errorResponse(err)
		}
		return connCommandResponse{OK: true}
	case opCustomMessage:
		resp, err := r.local.SendCustomMessage(ctx, port.CustomMessageRequest{
			AgentID:       agentID,
			Capability:    req.Capability,
			Type:          req.MsgType,
			CorrelationID: req.CorrelationID,
			Data:          req.Data,
		})
		if err != nil {
			return errorResponse(err)
		}
		return connCommandResponse{OK: true, CustomResp: &resp}
	case opRestart:
		prev, err := r.local.SendRestartCommand(ctx, agentID)
		if err != nil {
			return errorResponse(err)
		}
		return connCommandResponse{OK: true, PrevStartNano: prev}
	case opDisconnect:
		_ = r.local.InvalidateEnrollment(ctx, agentID, req.EnrollmentID)
		return connCommandResponse{OK: true}
	default:
		return connCommandResponse{OK: false, ErrCode: "UNKNOWN_OP", ErrMsg: string(req.Op)}
	}
}

func (r *LiveConnRouter) reply(msg *nats.Msg, resp connCommandResponse) {
	if msg.Reply == "" {
		return
	}
	payload, err := json.Marshal(resp)
	if err != nil {
		return
	}
	_ = msg.Respond(payload)
}

// PushRemoteConfig routes RemoteConfig pushes locally or across NATS Core to the owning replica.
func (r *LiveConnRouter) PushRemoteConfig(ctx context.Context, agentID domain.AgentID, enrollmentID string, cfgHash []byte, rawYAML []byte) error {
	if r.local != nil {
		err := r.local.PushRemoteConfig(ctx, agentID, enrollmentID, cfgHash, rawYAML)
		if err == nil || !errors.Is(err, port.ErrAgentOffline) {
			return err
		}
	}
	if r.conn == nil {
		return port.ErrAgentOffline
	}
	resp, err := r.requestRemote(ctx, agentID, connCommandRequest{
		Op:           opPushConfig,
		AgentID:      agentID.String(),
		EnrollmentID: enrollmentID,
		ConfigHash:   cfgHash,
		RawYAML:      rawYAML,
	})
	if err != nil {
		return err
	}
	if !resp.OK {
		return decodeConnErr(resp.ErrCode, resp.ErrMsg)
	}
	return nil
}

// SendCustomMessage routes synchronous CustomMessage RPCs locally or across NATS Core.
func (r *LiveConnRouter) SendCustomMessage(ctx context.Context, req port.CustomMessageRequest) (port.CustomMessageResponse, error) {
	if r.local != nil {
		resp, err := r.local.SendCustomMessage(ctx, req)
		if err == nil || !errors.Is(err, port.ErrAgentOffline) {
			return resp, err
		}
	}
	if r.conn == nil {
		return port.CustomMessageResponse{}, port.ErrAgentOffline
	}
	remoteResp, err := r.requestRemote(ctx, req.AgentID, connCommandRequest{
		Op:            opCustomMessage,
		AgentID:       req.AgentID.String(),
		Capability:    req.Capability,
		MsgType:       req.Type,
		CorrelationID: req.CorrelationID,
		Data:          req.Data,
	})
	if err != nil {
		return port.CustomMessageResponse{}, err
	}
	if !remoteResp.OK || remoteResp.CustomResp == nil {
		return port.CustomMessageResponse{}, decodeConnErr(remoteResp.ErrCode, remoteResp.ErrMsg)
	}
	return *remoteResp.CustomResp, nil
}

// SendRestartCommand routes native OpAMP restart commands locally or across NATS Core.
func (r *LiveConnRouter) SendRestartCommand(ctx context.Context, agentID domain.AgentID) (uint64, error) {
	if r.local != nil {
		prev, err := r.local.SendRestartCommand(ctx, agentID)
		if err == nil || !errors.Is(err, port.ErrAgentOffline) {
			return prev, err
		}
	}
	if r.conn == nil {
		return 0, port.ErrAgentOffline
	}
	resp, err := r.requestRemote(ctx, agentID, connCommandRequest{
		Op:      opRestart,
		AgentID: agentID.String(),
	})
	if err != nil {
		return 0, err
	}
	if !resp.OK {
		return 0, decodeConnErr(resp.ErrCode, resp.ErrMsg)
	}
	return resp.PrevStartNano, nil
}

// InvalidateEnrollment fences local sockets and forwards DISCONNECT to the owning remote replica.
func (r *LiveConnRouter) InvalidateEnrollment(ctx context.Context, agentID domain.AgentID, enrollmentID string) error {
	var localErr error
	if r.local != nil {
		localErr = r.local.InvalidateEnrollment(ctx, agentID, enrollmentID)
	}
	if r.conn == nil {
		return localErr
	}
	subject, ok, err := r.resolveTargetSubject(ctx, agentID)
	if err != nil {
		return errors.Join(localErr, err)
	}
	if !ok {
		return localErr
	}
	payload, err := json.Marshal(connCommandRequest{
		Op:           opDisconnect,
		AgentID:      agentID.String(),
		EnrollmentID: enrollmentID,
	})
	if err != nil {
		return errors.Join(localErr, err)
	}
	pubErr := r.conn.Publish(subject, payload)
	if pubErr == nil {
		_ = r.conn.FlushTimeout(time.Second)
	}
	return errors.Join(localErr, pubErr)
}

func (r *LiveConnRouter) resolveTargetSubject(ctx context.Context, agentID domain.AgentID) (string, bool, error) {
	if !r.isSharded() {
		return platformnats.ConnCommandSubject(agentID.String()), true, nil
	}
	ownerReplica, ok, err := r.routes.Lookup(ctx, agentID)
	if err != nil {
		return "", false, err
	}
	if !ok || ownerReplica == "" || ownerReplica == r.replicaID {
		return "", false, nil
	}
	return platformnats.ReplicaCommandSubject(ownerReplica), true, nil
}

func (r *LiveConnRouter) requestRemote(ctx context.Context, agentID domain.AgentID, req connCommandRequest) (connCommandResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx, cancel := context.WithTimeout(ctx, r.requestTimeout)
	defer cancel()

	subject, ok, err := r.resolveTargetSubject(reqCtx, agentID)
	if err != nil {
		return connCommandResponse{}, err
	}
	if !ok {
		return connCommandResponse{}, port.ErrAgentOffline
	}

	payload, err := json.Marshal(req)
	if err != nil {
		return connCommandResponse{}, err
	}
	msg, err := r.conn.RequestWithContext(reqCtx, subject, payload)
	if err != nil {
		if errors.Is(err, nats.ErrNoResponders) {
			return connCommandResponse{}, port.ErrAgentOffline
		}
		if req.Op == opCustomMessage && errors.Is(err, context.DeadlineExceeded) {
			return connCommandResponse{}, port.ErrCustomMessageTimeout
		}
		if req.Op == opRestart {
			return connCommandResponse{}, errors.Join(port.ErrCommandSendFailed, err)
		}
		return connCommandResponse{}, errors.Join(port.ErrRemotePushFailed, err)
	}
	var resp connCommandResponse
	if err := json.Unmarshal(msg.Data, &resp); err != nil {
		return connCommandResponse{}, fmt.Errorf("decode NATS conn command response: %w", err)
	}
	return resp, nil
}

func errorResponse(err error) connCommandResponse {
	code, msg := encodeConnErr(err)
	return connCommandResponse{OK: false, ErrCode: code, ErrMsg: msg}
}

func encodeConnErr(err error) (string, string) {
	switch {
	case errors.Is(err, port.ErrAgentOffline):
		return "OFFLINE", err.Error()
	case errors.Is(err, port.ErrCapabilityUnsupported):
		return "CAP_UNSUPPORTED", err.Error()
	case errors.Is(err, port.ErrCustomMessageTimeout):
		return "CUSTOM_TIMEOUT", err.Error()
	case errors.Is(err, port.ErrCustomMessagePayloadTooLarge):
		return "CUSTOM_TOO_LARGE", err.Error()
	case errors.Is(err, port.ErrCustomMessageBusy):
		return "CUSTOM_BUSY", err.Error()
	case errors.Is(err, port.ErrRestartCommandUnsupported):
		return "RESTART_UNSUPPORTED", err.Error()
	case errors.Is(err, port.ErrCommandSendFailed):
		return "COMMAND_SEND_FAILED", err.Error()
	case errors.Is(err, port.ErrRemotePushFailed):
		return "REMOTE_PUSH_FAILED", err.Error()
	default:
		return "INTERNAL", err.Error()
	}
}

func decodeConnErr(code, msg string) error {
	switch code {
	case "OFFLINE":
		return port.ErrAgentOffline
	case "CAP_UNSUPPORTED":
		return port.ErrCapabilityUnsupported
	case "CUSTOM_TIMEOUT":
		return port.ErrCustomMessageTimeout
	case "CUSTOM_TOO_LARGE":
		return port.ErrCustomMessagePayloadTooLarge
	case "CUSTOM_BUSY":
		return port.ErrCustomMessageBusy
	case "RESTART_UNSUPPORTED":
		return port.ErrRestartCommandUnsupported
	case "COMMAND_SEND_FAILED":
		return fmt.Errorf("%w: %s", port.ErrCommandSendFailed, msg)
	case "REMOTE_PUSH_FAILED":
		return fmt.Errorf("%w: %s", port.ErrRemotePushFailed, msg)
	default:
		return errors.New(msg)
	}
}
