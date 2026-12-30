// Package session owns process-local authenticated management connection leases.
package session

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

var (
	// ErrAgentOffline indicates no live authenticated OpAMP lease for push delivery.
	ErrAgentOffline = port.ErrAgentOffline
	// ErrRemotePushFailed indicates the live OpAMP socket rejected the RemoteConfig send.
	ErrRemotePushFailed = port.ErrRemotePushFailed
)

// RemoteConfigSendFunc delivers an AgentRemoteConfig frame over an active connection.
type RemoteConfigSendFunc func(ctx context.Context, cfgHash []byte, rawYAML []byte) error

// CustomMessageSendFunc delivers a CustomMessage frame over an active connection.
type CustomMessageSendFunc func(ctx context.Context, capability, msgType string, data []byte) error

// CommandSendFunc delivers a typed ServerToAgentCommand frame over an active connection.
type CommandSendFunc func(ctx context.Context) error

// LocalCommandRouter implements port.LiveCommandRouter directly over RAM Registry
// for single-replica Phase 1; wrapped by NATS Core router in Phase 3.
type LocalCommandRouter struct {
	Hub *Registry
}

var _ port.LiveCommandRouter = LocalCommandRouter{}

func (r LocalCommandRouter) PushRemoteConfig(ctx context.Context, agentID domain.AgentID, enrollmentID string, cfgHash []byte, rawYAML []byte) error {
	if r.Hub == nil {
		return ErrAgentOffline
	}
	return r.Hub.PushRemoteConfig(ctx, agentID, enrollmentID, cfgHash, rawYAML)
}

func (r LocalCommandRouter) SendCustomMessage(ctx context.Context, req port.CustomMessageRequest) (port.CustomMessageResponse, error) {
	if r.Hub == nil {
		return port.CustomMessageResponse{}, ErrAgentOffline
	}
	return r.Hub.SendCustomMessage(ctx, req)
}

func (r LocalCommandRouter) SendRestartCommand(ctx context.Context, agentID domain.AgentID) (uint64, error) {
	if r.Hub == nil {
		return 0, ErrAgentOffline
	}
	return r.Hub.SendRestartCommand(ctx, agentID)
}

func (r LocalCommandRouter) InvalidateEnrollment(_ context.Context, agentID domain.AgentID, enrollmentID string) error {
	if r.Hub == nil {
		return nil
	}
	r.Hub.InvalidateEnrollment(agentID, enrollmentID)
	return nil
}

// Connectivity describes observed management connectivity, not host health.
type Connectivity string

const (
	Unknown Connectivity = "UNKNOWN"
	Online  Connectivity = "ONLINE"
	Offline Connectivity = "OFFLINE"
)

// ConnectivityChangeEvent reports an edge-triggered ONLINE/OFFLINE transition
// for an Agent's live OpAMP session (never emitted per heartbeat).
type ConnectivityChangeEvent struct {
	AgentID      domain.AgentID
	EnrollmentID string
	Connectivity Connectivity
	LastSeenAt   time.Time
	OccurredAt   time.Time
}

// Snapshot is process-local evidence for the exact enrollment generation.
type Snapshot struct {
	AgentID        domain.AgentID
	EnrollmentID   string
	Status         Connectivity
	ConnectedAt    time.Time
	LastSeenAt     time.Time
	DisconnectedAt time.Time
}

// Lease is an opaque, process-local connection identity. It cannot be reused.
type Lease struct {
	principal               domain.Principal
	serial                  uint64
	generation              uint64
	disconnect              func()
	sendRemoteConfig        RemoteConfigSendFunc
	sendCustomMessage       CustomMessageSendFunc
	sendCommand             CommandSendFunc
	customCapabilities      map[string]struct{}
	connectedNotified       bool
	componentsReadyNotified bool
	effectiveConfigHashHex  string
	reportedConfigHashHex   string
	snapshot                Snapshot
	observation             Observation
	openedAt                time.Time
}

// Registry admits pending connections and selects one authenticated owner per Agent.
// Socket callbacks execute outside its lock; callers still authorize every message.
type Registry struct {
	mu sync.Mutex
	// Agent state operations use a fixed set of locks, so unrelated Agents do
	// not wait on Mongo I/O and registry lifetime does not grow a lock per Agent.
	agentLocks           [64]sync.Mutex
	serial               uint64
	store                port.ObservationStore
	remoteObserver       port.RemoteConfigObserver
	connectedObserver    port.AgentConnectedObserver
	healthObserver       port.HealthObserver
	hardwareObserver     port.HardwareObserver
	connectivityObserver func(ConnectivityChangeEvent)
	onAgentBound         func(domain.AgentID)
	onAgentUnbound       func(domain.AgentID)
	pending              map[*Lease]struct{}
	latest               map[domain.AgentID]*Lease
	customWaiters        map[customWaiterKey]chan port.CustomMessageResponse

	persistenceMu      sync.Mutex
	persistenceDirty   map[domain.AgentID]pendingObservation
	persistenceNotify  chan struct{}
	persistenceFlush   time.Duration
	persistenceCancel  context.CancelFunc
	persistenceDone    chan struct{}
	persistenceLogger  *slog.Logger
	persistenceStarted bool
	persistenceStopped bool
}

// NewRegistry starts with no connectivity evidence, including after restart.
func NewRegistry() *Registry {
	return &Registry{
		pending:       make(map[*Lease]struct{}),
		latest:        make(map[domain.AgentID]*Lease),
		customWaiters: make(map[customWaiterKey]chan port.CustomMessageResponse),
	}
}

// Open registers a socket after handshake authentication, before UID authorization.
// A pending socket is not ONLINE. The disconnect function must be idempotent.
func (r *Registry) Open(p domain.Principal, disconnect func()) *Lease {
	if !p.Valid() || disconnect == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.serial++
	l := &Lease{principal: p, serial: r.serial, openedAt: time.Now().UTC(), disconnect: disconnect, snapshot: Snapshot{AgentID: p.AgentID(), EnrollmentID: p.EnrollmentID(), Status: Unknown}}
	r.pending[l] = struct{}{}
	return l
}

func (r *Registry) agentLock(id domain.AgentID) *sync.Mutex {
	// FNV-1a selects a stable shard without allocating a per-Agent lock entry.
	hash := uint32(2166136261)
	for _, value := range id.String() {
		hash = (hash ^ uint32(value)) * 16777619
	}
	return &r.agentLocks[hash%uint32(len(r.agentLocks))]
}

// Accept records an already-authorized message, rejecting superseded leases.
// A delayed first report from an older admitted connection cannot steal ownership.
func (r *Registry) Accept(l *Lease, now time.Time) bool {
	if l == nil {
		return false
	}
	agentLock := r.agentLock(l.principal.AgentID())
	agentLock.Lock()
	r.mu.Lock()
	if _, ok := r.pending[l]; !ok {
		r.mu.Unlock()
		agentLock.Unlock()
		return false
	}
	id := l.principal.AgentID()
	old := r.latest[id]
	if old != nil && old.serial > l.serial {
		r.mu.Unlock()
		agentLock.Unlock()
		return false
	}
	if old != nil && old.principal.EnrollmentID() == l.principal.EnrollmentID() {
		l.generation = old.generation
	}
	wasOnline := false
	if old != nil && old.snapshot.Status == Online {
		_, wasOnline = r.pending[old]
	}
	// Fence older pending leases as well as the former owner. Otherwise an
	// old first report could be admitted after historical evidence is evicted.
	var closes []func()
	for candidate := range r.pending {
		if candidate.principal.AgentID() == id && candidate.serial < l.serial {
			closes = append(closes, candidate.disconnect)
			r.endLocked(candidate, now)
		}
	}
	if l.snapshot.ConnectedAt.IsZero() {
		l.snapshot.ConnectedAt = now
	}
	l.snapshot.Status = Online
	l.snapshot.LastSeenAt = now
	r.latest[id] = l
	onBound := r.onAgentBound
	var connChangeObs func(ConnectivityChangeEvent)
	var connChangeEvt *ConnectivityChangeEvent
	if !wasOnline && r.connectivityObserver != nil {
		connChangeObs = r.connectivityObserver
		connChangeEvt = &ConnectivityChangeEvent{
			AgentID:      id,
			EnrollmentID: l.principal.EnrollmentID(),
			Connectivity: Online,
			LastSeenAt:   now,
			OccurredAt:   now,
		}
	}
	var connObserver port.AgentConnectedObserver
	var connEvent *port.AgentConnectedEvent
	if !l.connectedNotified {
		l.connectedNotified = true
		if r.connectedObserver != nil {
			connObserver = r.connectedObserver
			connEvent = &port.AgentConnectedEvent{
				AgentID:            id,
				EnrollmentID:       l.principal.EnrollmentID(),
				ComponentsComplete: l.observation.Components.Complete,
				ConnectedAt:        now,
			}
		}
	}
	r.mu.Unlock()
	agentLock.Unlock()
	for _, closeConn := range closes {
		closeConn()
	}
	if onBound != nil {
		onBound(id)
	}
	if connChangeObs != nil && connChangeEvt != nil {
		connChangeObs(*connChangeEvt)
	}
	if connObserver != nil && connEvent != nil {
		connObserver.OnAgentConnected(context.Background(), *connEvent)
	}
	return true
}

// SetRouteHooks registers callbacks when a live local Agent lease becomes bound or unbound.
func (r *Registry) SetRouteHooks(onBound, onUnbound func(domain.AgentID)) {
	r.mu.Lock()
	r.onAgentBound = onBound
	r.onAgentUnbound = onUnbound
	r.mu.Unlock()
}

// SetConnectivityObserver registers an edge-triggered callback invoked outside
// registry locks when an Agent transitions between ONLINE and OFFLINE.
func (r *Registry) SetConnectivityObserver(observer func(ConnectivityChangeEvent)) {
	r.mu.Lock()
	r.connectivityObserver = observer
	r.mu.Unlock()
}

// HasLiveSession reports whether agentID currently has an active online local lease.
func (r *Registry) HasLiveSession(agentID domain.AgentID) bool {
	agentLock := r.agentLock(agentID)
	agentLock.Lock()
	defer agentLock.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	l := r.latest[agentID]
	if l == nil || l.snapshot.Status != Online {
		return false
	}
	_, ok := r.pending[l]
	return ok
}

// SetAgentConnectedObserver registers an outbound observer invoked when an Agent
// transitions online or finishes reporting AvailableComponents.
func (r *Registry) SetAgentConnectedObserver(observer port.AgentConnectedObserver) {
	r.mu.Lock()
	r.connectedObserver = observer
	r.mu.Unlock()
}

// SetRemoteConfigObserver registers an outbound observer for RemoteConfigStatus,
// EffectiveConfig, and Health updates without coupling session to rollout.
func (r *Registry) SetRemoteConfigObserver(observer port.RemoteConfigObserver) {
	r.mu.Lock()
	r.remoteObserver = observer
	r.mu.Unlock()
}

// BindRemoteConfigSender attaches the connection-scoped RemoteConfig sender to a
// live lease after UID authorization.
func (r *Registry) BindRemoteConfigSender(l *Lease, send RemoteConfigSendFunc) {
	if l == nil || send == nil {
		return
	}
	agentLock := r.agentLock(l.principal.AgentID())
	agentLock.Lock()
	defer agentLock.Unlock()
	r.mu.Lock()
	if _, ok := r.pending[l]; ok {
		l.sendRemoteConfig = send
	}
	r.mu.Unlock()
}

// CurrentEnrollmentID returns the active enrollment ID for an Agent if it holds
// a live online OpAMP lease.
func (r *Registry) CurrentEnrollmentID(agentID domain.AgentID) (string, bool) {
	agentLock := r.agentLock(agentID)
	agentLock.Lock()
	defer agentLock.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	l := r.latest[agentID]
	if l == nil || l.snapshot.Status != Online {
		return "", false
	}
	if _, ok := r.pending[l]; !ok {
		return "", false
	}
	return l.principal.EnrollmentID(), true
}

// GetLiveConfigEvidence returns the latest applied/effective hash and health state observed on the active lease.
func (r *Registry) GetLiveConfigEvidence(agentID domain.AgentID, enrollmentID string) (reportedHashHex, effectiveHashHex, remoteConfigStatus string, healthy bool) {
	agentLock := r.agentLock(agentID)
	agentLock.Lock()
	defer agentLock.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	l := r.latest[agentID]
	if l == nil || l.snapshot.Status != Online || l.principal.EnrollmentID() != enrollmentID {
		return "", "", "", false
	}
	if _, ok := r.pending[l]; !ok {
		return "", "", "", false
	}
	return l.reportedConfigHashHex, l.effectiveConfigHashHex, l.observation.RemoteConfigStatus, l.observation.Health == "HEALTHY"
}

// ListLiveAgents returns bounded live descriptors for all online leases for Policy/Drift evaluation.
func (r *Registry) ListLiveAgents() []domain.LiveAgentDescriptor {
	r.mu.Lock()
	defer r.mu.Unlock()

	out := make([]domain.LiveAgentDescriptor, 0, len(r.latest))
	for _, l := range r.latest {
		if l == nil || l.snapshot.Status != Online {
			continue
		}
		if _, ok := r.pending[l]; !ok {
			continue
		}
		out = append(out, domain.LiveAgentDescriptor{
			AgentID:                l.principal.AgentID(),
			EnrollmentID:           l.principal.EnrollmentID(),
			OS:                     l.observation.Description.OS,
			Env:                    l.observation.Description.Env,
			HostTags:               maps.Clone(l.observation.Description.HostTags),
			ComponentsComplete:     l.observation.Components.Complete,
			EffectiveConfigHashHex: l.effectiveConfigHashHex,
			ReportedConfigHashHex:  l.reportedConfigHashHex,
		})
	}
	return out
}

// PushRemoteConfig delivers raw OTel YAML and its 32-byte hash over the live
// authorized OpAMP connection for the exact agent and enrollment generation.
func (r *Registry) PushRemoteConfig(ctx context.Context, agentID domain.AgentID, enrollmentID string, cfgHash []byte, rawYAML []byte) error {
	if ctx == nil || ctx.Err() != nil {
		return ErrRemotePushFailed
	}
	agentLock := r.agentLock(agentID)
	agentLock.Lock()
	r.mu.Lock()
	l := r.latest[agentID]
	var send RemoteConfigSendFunc
	if l != nil && l.snapshot.Status == Online && l.principal.EnrollmentID() == enrollmentID {
		if _, ok := r.pending[l]; ok {
			send = l.sendRemoteConfig
		}
	}
	r.mu.Unlock()
	agentLock.Unlock()
	if send == nil {
		return ErrAgentOffline
	}
	if err := send(ctx, slices.Clone(cfgHash), slices.Clone(rawYAML)); err != nil {
		return errors.Join(ErrRemotePushFailed, err)
	}
	return nil
}

// Close ends only the given lease; late close callbacks cannot end a newer owner.
func (r *Registry) Close(l *Lease, now time.Time) {
	if l == nil {
		return
	}
	id := l.principal.AgentID()
	agentLock := r.agentLock(id)
	agentLock.Lock()
	r.mu.Lock()
	wasOnlineOwner := r.latest[id] == l && l.snapshot.Status == Online
	r.endLocked(l, now)
	cur := r.latest[id]
	stillOnline := false
	if cur != nil && cur.snapshot.Status == Online {
		_, stillOnline = r.pending[cur]
	}
	var onUnbound func(domain.AgentID)
	var connChangeObs func(ConnectivityChangeEvent)
	var connChangeEvt *ConnectivityChangeEvent
	if wasOnlineOwner && !stillOnline {
		onUnbound = r.onAgentUnbound
		if r.connectivityObserver != nil {
			connChangeObs = r.connectivityObserver
			connChangeEvt = &ConnectivityChangeEvent{
				AgentID:      id,
				EnrollmentID: l.principal.EnrollmentID(),
				Connectivity: Offline,
				LastSeenAt:   l.snapshot.LastSeenAt,
				OccurredAt:   now,
			}
		}
	}
	r.mu.Unlock()
	agentLock.Unlock()
	if onUnbound != nil {
		onUnbound(id)
	}
	if connChangeObs != nil && connChangeEvt != nil {
		connChangeObs(*connChangeEvt)
	}
}

func (r *Registry) endLocked(l *Lease, now time.Time) {
	if _, ok := r.pending[l]; !ok {
		return
	}
	delete(r.pending, l)
	l.snapshot.Status = Offline
	l.snapshot.DisconnectedAt = now
	l.disconnect = nil
	l.sendRemoteConfig = nil
	l.sendCustomMessage = nil
	l.sendCommand = nil
}

// InvalidateEnrollment fences pending and current sockets after durable unlink.
// A retry for an older enrollment cannot invalidate a newly enrolled Agent.
func (r *Registry) InvalidateEnrollment(agentID domain.AgentID, enrollmentID string) {
	r.mu.Lock()
	candidates := make([]*Lease, 0)
	for l := range r.pending {
		if l.principal.AgentID() == agentID && l.principal.EnrollmentID() == enrollmentID {
			candidates = append(candidates, l)
		}
	}
	onUnbound := r.onAgentUnbound
	connChangeObs := r.connectivityObserver
	r.mu.Unlock()
	var closes []func()
	now := time.Now().UTC()
	var offlineEvt *ConnectivityChangeEvent
	lock := r.agentLock(agentID)
	for _, l := range candidates {
		lock.Lock()
		r.mu.Lock()
		if _, ok := r.pending[l]; ok && l.principal.EnrollmentID() == enrollmentID {
			if r.latest[agentID] == l && l.snapshot.Status == Online {
				offlineEvt = &ConnectivityChangeEvent{
					AgentID:      agentID,
					EnrollmentID: l.principal.EnrollmentID(),
					Connectivity: Offline,
					LastSeenAt:   l.snapshot.LastSeenAt,
					OccurredAt:   now,
				}
			}
			closes = append(closes, l.disconnect)
			r.endLocked(l, now)
		}
		r.mu.Unlock()
		lock.Unlock()
	}
	for _, closeConn := range closes {
		closeConn()
	}
	if len(closes) > 0 && !r.HasLiveSession(agentID) {
		if onUnbound != nil {
			onUnbound(agentID)
		}
		if offlineEvt != nil && connChangeObs != nil {
			connChangeObs(*offlineEvt)
		}
	}
}

// Get returns evidence for an exact enrollment. Silence past the caller's
// freshness budget becomes UNKNOWN, not proof of a disconnected socket.
func (r *Registry) Get(agentID domain.AgentID, enrollmentID string, now time.Time, freshness time.Duration) Snapshot {
	agentLock := r.agentLock(agentID)
	agentLock.Lock()
	defer agentLock.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	l := r.latest[agentID]
	if l == nil || l.principal.EnrollmentID() != enrollmentID {
		return Snapshot{AgentID: agentID, EnrollmentID: enrollmentID, Status: Unknown}
	}
	result := l.snapshot
	if result.Status == Online && (freshness <= 0 || now.Sub(result.LastSeenAt) > freshness) {
		result.Status = Unknown
	}
	return result
}
