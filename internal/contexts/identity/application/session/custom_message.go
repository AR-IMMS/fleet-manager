package session

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

const maxPendingCustomWaitersPerAgent = 8

type customWaiterKey struct {
	agentID       domain.AgentID
	capability    string
	correlationID string
}

type customEnvelope struct {
	CorrelationID string `json:"correlation_id"`
}

// BindCustomMessageSender attaches a CustomMessage send callback to a live pending lease.
func (r *Registry) BindCustomMessageSender(l *Lease, send CustomMessageSendFunc) {
	if l == nil || send == nil {
		return
	}
	agentLock := r.agentLock(l.principal.AgentID())
	agentLock.Lock()
	defer agentLock.Unlock()
	r.mu.Lock()
	if _, ok := r.pending[l]; ok {
		l.sendCustomMessage = send
	}
	r.mu.Unlock()
}

// UpdateCustomCapabilities replaces the advertised CustomCapabilities set for a live lease.
func (r *Registry) UpdateCustomCapabilities(l *Lease, capabilities []string) {
	if l == nil {
		return
	}
	agentLock := r.agentLock(l.principal.AgentID())
	agentLock.Lock()
	defer agentLock.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.pending[l]; !ok {
		return
	}
	next := make(map[string]struct{}, len(capabilities))
	for _, c := range capabilities {
		trimmed := strings.TrimSpace(c)
		if trimmed != "" {
			next[trimmed] = struct{}{}
		}
	}
	l.customCapabilities = next
}

// SendCustomMessage sends a bounded OpAMP CustomMessage and waits for the correlated reply
// within ctx deadline without holding Registry or agent locks across socket/network wait.
func (r *Registry) SendCustomMessage(ctx context.Context, req port.CustomMessageRequest) (port.CustomMessageResponse, error) {
	if ctx == nil || ctx.Err() != nil {
		return port.CustomMessageResponse{}, port.ErrCustomMessageTimeout
	}
	if req.Capability == "" || req.Type == "" || req.CorrelationID == "" {
		return port.CustomMessageResponse{}, ErrRemotePushFailed
	}
	if len(req.Data) > port.MaxCustomMessageBytes {
		return port.CustomMessageResponse{}, port.ErrCustomMessagePayloadTooLarge
	}

	key := customWaiterKey{
		agentID:       req.AgentID,
		capability:    req.Capability,
		correlationID: req.CorrelationID,
	}
	waitCh := make(chan port.CustomMessageResponse, 1)

	agentLock := r.agentLock(req.AgentID)
	agentLock.Lock()
	r.mu.Lock()
	l := r.latest[req.AgentID]
	var send CustomMessageSendFunc
	var capSupported bool
	if l != nil && l.snapshot.Status == Online {
		if _, ok := r.pending[l]; ok {
			send = l.sendCustomMessage
			_, capSupported = l.customCapabilities[req.Capability]
		}
	}
	if send == nil {
		r.mu.Unlock()
		agentLock.Unlock()
		return port.CustomMessageResponse{}, ErrAgentOffline
	}
	if !capSupported {
		r.mu.Unlock()
		agentLock.Unlock()
		return port.CustomMessageResponse{}, port.ErrCapabilityUnsupported
	}
	if r.customWaiters == nil {
		r.customWaiters = make(map[customWaiterKey]chan port.CustomMessageResponse)
	}
	inFlight := 0
	for k := range r.customWaiters {
		if k.agentID == req.AgentID {
			inFlight++
		}
	}
	if inFlight >= maxPendingCustomWaitersPerAgent {
		r.mu.Unlock()
		agentLock.Unlock()
		return port.CustomMessageResponse{}, port.ErrCustomMessageBusy
	}
	r.customWaiters[key] = waitCh
	r.mu.Unlock()
	agentLock.Unlock()

	defer func() {
		r.mu.Lock()
		delete(r.customWaiters, key)
		r.mu.Unlock()
	}()

	if err := send(ctx, req.Capability, req.Type, slices.Clone(req.Data)); err != nil {
		return port.CustomMessageResponse{}, errors.Join(ErrRemotePushFailed, err)
	}

	select {
	case resp := <-waitCh:
		return resp, nil
	case <-ctx.Done():
		return port.CustomMessageResponse{}, port.ErrCustomMessageTimeout
	}
}

// DeliverCustomMessage routes an incoming AgentToServer.CustomMessage to its matching correlation waiter.
func (r *Registry) DeliverCustomMessage(l *Lease, capability, msgType string, data []byte) bool {
	if l == nil || capability == "" || len(data) == 0 || len(data) > port.MaxCustomMessageBytes {
		return false
	}
	var env customEnvelope
	if err := json.Unmarshal(data, &env); err != nil || strings.TrimSpace(env.CorrelationID) == "" {
		return false
	}

	key := customWaiterKey{
		agentID:       l.principal.AgentID(),
		capability:    capability,
		correlationID: strings.TrimSpace(env.CorrelationID),
	}

	r.mu.Lock()
	if _, ok := r.pending[l]; !ok || r.latest[l.principal.AgentID()] != l {
		r.mu.Unlock()
		return false
	}
	waitCh, ok := r.customWaiters[key]
	r.mu.Unlock()
	if !ok {
		return false
	}

	resp := port.CustomMessageResponse{
		Capability: capability,
		Type:       msgType,
		Data:       slices.Clone(data),
	}
	select {
	case waitCh <- resp:
		return true
	default:
		return false
	}
}
