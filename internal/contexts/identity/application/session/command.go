package session

import (
	"context"
	"errors"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// SetHealthObserver registers an outbound observer invoked when an Agent reports OpAMP Health.
func (r *Registry) SetHealthObserver(observer port.HealthObserver) {
	r.mu.Lock()
	r.healthObserver = observer
	r.mu.Unlock()
}

// SetHardwareObserver registers an outbound observer invoked when an Agent reports host hardware metadata.
func (r *Registry) SetHardwareObserver(observer port.HardwareObserver) {
	r.mu.Lock()
	r.hardwareObserver = observer
	r.mu.Unlock()
}

// BindCommandSender attaches the connection-scoped Command sender to a live lease after UID authorization.
func (r *Registry) BindCommandSender(l *Lease, send CommandSendFunc) {
	if l == nil || send == nil {
		return
	}
	agentLock := r.agentLock(l.principal.AgentID())
	agentLock.Lock()
	defer agentLock.Unlock()
	r.mu.Lock()
	if _, ok := r.pending[l]; ok {
		l.sendCommand = send
	}
	r.mu.Unlock()
}

// SendRestartCommand verifies live lease + AcceptsRestartCommand capability and sends native CommandType_Restart.
func (r *Registry) SendRestartCommand(ctx context.Context, agentID domain.AgentID) (uint64, error) {
	if ctx == nil || ctx.Err() != nil {
		return 0, port.ErrCommandSendFailed
	}
	agentLock := r.agentLock(agentID)
	agentLock.Lock()
	r.mu.Lock()
	l := r.latest[agentID]
	var (
		send          CommandSendFunc
		prevStartNano uint64
		supported     bool
	)
	if l != nil && l.snapshot.Status == Online {
		if _, ok := r.pending[l]; ok && l.sendCommand != nil {
			send = l.sendCommand
			supported = l.observation.AdvertisedCapabilities&AcceptsRestartCommand != 0
			prevStartNano = l.observation.HealthDetail.StartTimeUnixNano
		}
	}
	r.mu.Unlock()
	agentLock.Unlock()

	if send == nil {
		return 0, ErrAgentOffline
	}
	if !supported {
		return 0, port.ErrRestartCommandUnsupported
	}
	if err := send(ctx); err != nil {
		return 0, errors.Join(port.ErrCommandSendFailed, err)
	}
	return prevStartNano, nil
}

// LiveHealth returns the latest in-memory normalized OpAMP Health snapshot for an online lease.
func (r *Registry) LiveHealth(agentID domain.AgentID) (port.AgentHealthSnapshot, bool) {
	agentLock := r.agentLock(agentID)
	agentLock.Lock()
	defer agentLock.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()

	l := r.latest[agentID]
	if l == nil || l.snapshot.Status != Online {
		return port.AgentHealthSnapshot{}, false
	}
	if _, ok := r.pending[l]; !ok {
		return port.AgentHealthSnapshot{}, false
	}
	detail := l.observation.HealthDetail
	return port.AgentHealthSnapshot{
		Live:               true,
		RestartSupported:   l.observation.AdvertisedCapabilities&AcceptsRestartCommand != 0,
		Healthy:            detail.Healthy,
		StartTimeUnixNano:  detail.StartTimeUnixNano,
		Status:             detail.Status,
		LastError:          detail.LastError,
		StatusTimeUnixNano: detail.StatusTimeUnixNano,
		OS:                 l.observation.Description.OS,
		Architecture:       l.observation.Description.Architecture,
		ServiceVersion:     l.observation.Description.ServiceVersion,
		Components:         toPortHealthEntries(detail.Components),
		ReportedAt:         l.observation.HealthAt,
	}, true
}

func toPortHealthEntries(in []domain.ComponentHealthEntry) []port.ComponentHealthEntry {
	if len(in) == 0 {
		return nil
	}
	out := make([]port.ComponentHealthEntry, len(in))
	for i, c := range in {
		out[i] = port.ComponentHealthEntry{
			ComponentID:        c.ComponentID,
			Kind:               c.Kind,
			Pipeline:           c.Pipeline,
			Status:             c.Status,
			Healthy:            c.Healthy,
			LastError:          c.LastError,
			StatusTimeUnixNano: c.StatusTimeUnixNano,
		}
	}
	return out
}
