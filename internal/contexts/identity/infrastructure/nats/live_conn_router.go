package nats

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	platformnats "github.com/AR-IMMS/fleet-manager/internal/platform/nats"
	"github.com/nats-io/nats.go"
)

type connCommandOp string

const (
	opPushConfig    connCommandOp = "PUSH_CONFIG"
	opCustomMessage connCommandOp = "CUSTOM_MESSAGE"
	opRestart       connCommandOp = "RESTART"
	opDisconnect    connCommandOp = "DISCONNECT"

	defaultRequestTimeout = 5 * time.Second
)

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

// LiveConnRouter wraps a local LiveCommandRouter with NATS Core request-reply
// routing so live OpAMP commands and revocations reach whichever replica holds
// the Agent's active WebSocket connection.
type LiveConnRouter struct {
	local          port.LiveCommandRouter
	binder         port.RouteHookBinder
	conn           *nats.Conn
	requestTimeout time.Duration
	logger         *slog.Logger

	mu     sync.Mutex
	subs   map[domain.AgentID]*nats.Subscription
	closed bool
}

var _ port.LiveCommandRouter = (*LiveConnRouter)(nil)

// NewLiveConnRouter constructs a multi-replica command router over NATS Core.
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

func (r *LiveConnRouter) onAgentBound(agentID domain.AgentID) {
	if r.conn == nil || !agentID.Valid() {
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
	r.mu.Lock()
	sub := r.subs[agentID]
	delete(r.subs, agentID)
	r.mu.Unlock()
	if sub != nil {
		_ = sub.Unsubscribe()
	}
}

// Close detaches route hooks and unsubscribes all per-agent NATS Core handlers.
func (r *LiveConnRouter) Close(_ context.Context) error {
	if r == nil {
		return nil
	}
	if r.binder != nil {
		r.binder.SetRouteHooks(nil, nil)
	}
	r.mu.Lock()
	r.closed = true
	subs := r.subs
	r.subs = make(map[domain.AgentID]*nats.Subscription)
	r.mu.Unlock()

	var errs []error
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
	resp, err := r.requestRemote(ctx, connCommandRequest{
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
	remoteResp, err := r.requestRemote(ctx, connCommandRequest{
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
	resp, err := r.requestRemote(ctx, connCommandRequest{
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

// InvalidateEnrollment fences local sockets and broadcasts DISCONNECT to any remote replica.
func (r *LiveConnRouter) InvalidateEnrollment(ctx context.Context, agentID domain.AgentID, enrollmentID string) error {
	var localErr error
	if r.local != nil {
		localErr = r.local.InvalidateEnrollment(ctx, agentID, enrollmentID)
	}
	if r.conn == nil {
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
	pubErr := r.conn.Publish(platformnats.ConnCommandSubject(agentID.String()), payload)
	if pubErr == nil {
		_ = r.conn.FlushTimeout(time.Second)
	}
	return errors.Join(localErr, pubErr)
}

func (r *LiveConnRouter) requestRemote(ctx context.Context, req connCommandRequest) (connCommandResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx, cancel := context.WithTimeout(ctx, r.requestTimeout)
	defer cancel()

	payload, err := json.Marshal(req)
	if err != nil {
		return connCommandResponse{}, err
	}
	msg, err := r.conn.RequestWithContext(reqCtx, platformnats.ConnCommandSubject(req.AgentID), payload)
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
