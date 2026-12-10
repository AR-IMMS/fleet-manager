package opamp

import (
	"context"
	"errors"
	"net"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/session"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"github.com/gorilla/websocket"
	"github.com/open-telemetry/opamp-go/protobufs"
	"google.golang.org/protobuf/proto"
)

// TestG013G014WireLifecycle exercises the real SDK listener and wire encoding,
// using synthetic identity verification (not a database or native Supervisor).
// It reads the same internal registry that future inventory queries will use.
func TestG013G014WireLifecycle(t *testing.T) {
	const agent = "bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5"
	const gen1 = "enrollment-001"
	const gen2 = "enrollment-002"
	verify := func(ctx context.Context, token string) (domain.Principal, error) {
		if token == "gen2" {
			return domain.NewPrincipal(agent, gen2, "credential-002")
		}
		return validVerifier(ctx, token)
	}
	p, err := verify(t.Context(), "valid")
	if err != nil {
		t.Fatal(err)
	}
	id := p.AgentID()
	uid := make([]byte, 16)
	uid[0] = 1
	srv := newTestServer(t, serverConfig(t), verify)
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	registry := srv.callbacks.Sessions()
	get := func(enrollment string) session.Snapshot {
		return registry.Get(id, enrollment, time.Now().UTC(), time.Minute)
	}
	observe := func(t *testing.T, enrollment string) session.Observation {
		t.Helper()
		obs, ok := registry.GetObservation(id, enrollment)
		if !ok {
			t.Fatal("expected observation is missing")
		}
		return obs
	}
	owner := t
	var first, second *websocket.Conn
	var initial session.Observation
	var initialSeen time.Time
	full := func(seq uint64, hostname string) *protobufs.AgentToServer {
		return &protobufs.AgentToServer{InstanceUid: uid, SequenceNum: seq,
			AgentDescription: &protobufs.AgentDescription{IdentifyingAttributes: []*protobufs.KeyValue{
				stringAttribute("service.name", "wire-test-collector"), stringAttribute("host.name", hostname),
				stringAttribute("service.version", "0.160.0"), stringAttribute("os.type", "windows"),
			}}, Health: &protobufs.ComponentHealth{Healthy: true}}
	}
	if !t.Run("a_pending_is_unknown", func(t *testing.T) {
		first = wireDial(t, owner, srv, "valid")
		if get(gen1).Status != session.Unknown {
			t.Fatal("handshake alone became online")
		}
		if _, ok := registry.GetObservation(id, gen1); ok {
			t.Fatal("observation before report")
		}
	}) {
		return
	}
	if !t.Run("b_authenticated_report", func(t *testing.T) {
		reply := wireExchange(t, first, full(1, "worker-a"))
		wireRequireFullState(t, reply)
		state := get(gen1)
		initial = observe(t, gen1)
		initialSeen = state.LastSeenAt
		if state.Status != session.Online || state.ConnectedAt.IsZero() || initialSeen.IsZero() ||
			initial.Description.Hostname != "worker-a" || initial.Health != "HEALTHY" || initial.Sequence != 1 {
			t.Fatal("authenticated report not reflected in internal query")
		}
	}) {
		return
	}
	if !t.Run("c_partial_report_and_last_seen", func(t *testing.T) {
		time.Sleep(20 * time.Millisecond)
		wireExchange(t, first, &protobufs.AgentToServer{InstanceUid: uid, SequenceNum: 2, Health: &protobufs.ComponentHealth{Healthy: false}})
		obs := observe(t, gen1)
		if !reflect.DeepEqual(obs.Description, initial.Description) || !obs.DescriptionAt.Equal(initial.DescriptionAt) ||
			obs.Health != "UNHEALTHY" || !obs.HealthAt.After(initial.HealthAt) || !get(gen1).LastSeenAt.After(initialSeen) {
			t.Fatal("partial merge or independent freshness failed")
		}
	}) {
		return
	}
	if !t.Run("d_duplicate_report_fenced", func(t *testing.T) {
		before := observe(t, gen1)
		wireRequireFullState(t, wireExchange(t, first, full(2, "must-not-overwrite")))
		if after := observe(t, gen1); !reflect.DeepEqual(after, before) {
			t.Fatal("duplicate report altered observation")
		}
	}) {
		return
	}
	if !t.Run("e_gap_requests_full_state", func(t *testing.T) {
		wireRequireFullState(t, wireExchange(t, first, &protobufs.AgentToServer{InstanceUid: uid, SequenceNum: 4}))
		obs := observe(t, gen1)
		if obs.Sequence != 4 || !obs.DescriptionAt.IsZero() || !obs.HealthAt.IsZero() {
			t.Fatal("sequence gap retained uncertain state")
		}
		wireExchange(t, first, full(5, "worker-a"))
		if observe(t, gen1).Description.Hostname != "worker-a" {
			t.Fatal("full report did not restore evidence")
		}
	}) {
		return
	}
	if !t.Run("f_silent_evidence_becomes_unknown", func(t *testing.T) {
		// Advance query time only: this is NOT an actual heartbeat timeout test.
		if registry.Get(id, gen1, time.Now().UTC().Add(2*time.Minute), time.Minute).Status != session.Unknown {
			t.Fatal("expired evidence incorrectly online")
		}
		wireExchange(t, first, &protobufs.AgentToServer{InstanceUid: uid, SequenceNum: 6})
		if get(gen1).Status != session.Online {
			t.Fatal("fresh evidence failed to restore online")
		}
	}) {
		return
	}
	if !t.Run("g_reconnect_replaces_old_socket", func(t *testing.T) {
		second = wireDial(t, owner, srv, "valid")
		wireRequireFullState(t, wireExchange(t, second, full(1, "worker-reconnected")))
		wireRequireClosed(t, first)
		if get(gen1).Status != session.Online || observe(t, gen1).Description.Hostname != "worker-reconnected" {
			t.Fatal("replacement connection lost ownership")
		}
	}) {
		return
	}
	if !t.Run("h_invalidation_and_generation_fence", func(t *testing.T) {
		// Invoke the same registry hook used after a successful unlink. This is
		// not a durable revoke transaction; identity verification is synthetic.
		registry.InvalidateEnrollment(id, gen1)
		wireRequireClosed(t, second)
		if get(gen1).Status != session.Offline || observe(t, gen1).Description.Hostname != "worker-reconnected" {
			t.Fatal("invalidation or last-known evidence failed")
		}
		third := wireDial(t, owner, srv, "gen2")
		wireExchange(t, third, full(1, "worker-gen2"))
		registry.InvalidateEnrollment(id, gen1)
		wireExchange(t, third, &protobufs.AgentToServer{InstanceUid: uid, SequenceNum: 2})
		if get(gen2).Status != session.Online || get(gen1).Status != session.Unknown {
			t.Fatal("old generation affected new owner")
		}
		if _, ok := registry.GetObservation(id, gen1); ok {
			t.Fatal("old enrollment observation crossed generation")
		}
		if observe(t, gen2).Description.Hostname != "worker-gen2" {
			t.Fatal("new generation observation missing")
		}
		if err := third.Close(); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(3 * time.Second)
		for get(gen2).Status != session.Offline && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		if get(gen2).Status != session.Offline {
			t.Fatal("client socket close not reflected")
		}
	}) {
		return
	}
	t.Run("i_restart_requires_new_evidence", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if err := srv.Stop(ctx); err != nil {
			t.Fatal(err)
		}
		fresh := newTestServer(t, serverConfig(t), verify)
		if err := fresh.Start(); err != nil {
			t.Fatal(err)
		}
		r := fresh.callbacks.Sessions()
		if r.Get(id, gen2, time.Now().UTC(), time.Minute).Status != session.Unknown {
			t.Fatal("new process registry reported stale online state")
		}
		// Baseline only: observation is currently transient, NOT durable.
		if _, ok := r.GetObservation(id, gen2); ok {
			t.Fatal("unexpected evidence in fresh registry; update baseline test if persistence is added")
		}
		conn := wireDial(t, owner, fresh, "gen2")
		wireExchange(t, conn, full(1, "worker-gen2"))
		if r.Get(id, gen2, time.Now().UTC(), time.Minute).Status != session.Online {
			t.Fatal("reconnect after server restart failed")
		}
		if obs, ok := r.GetObservation(id, gen2); !ok || obs.Description.Hostname != "worker-gen2" {
			t.Fatal("observation not restored by new report")
		}
	})
}

// Use the same native OpAMP framing as server_integration_test.go.
func wireDial(t, owner *testing.T, srv *OpAMPServer, token string) *websocket.Conn {
	t.Helper()
	dialer := websocket.Dialer{HandshakeTimeout: 3 * time.Second}
	conn, resp, err := dialer.Dial("ws://"+srv.Addr().String()+srv.config.OpAMPPath, http.Header{"Authorization": []string{"Bearer " + token}})
	if resp != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	// Parent owns the connection lifetime; individual stages share sockets.
	owner.Cleanup(func() { _ = conn.Close() })
	return conn
}

func wireExchange(t *testing.T, conn *websocket.Conn, msg *protobufs.AgentToServer) *protobufs.ServerToAgent {
	t.Helper()
	payload, err := proto.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	if err = conn.SetWriteDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if err = conn.WriteMessage(websocket.BinaryMessage, append([]byte{0}, payload...)); err != nil {
		t.Fatal(err)
	}
	if err = conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	kind, raw, err := conn.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	if kind != websocket.BinaryMessage || len(raw) == 0 || raw[0] != 0 {
		t.Fatal("invalid OpAMP response framing")
	}
	var reply protobufs.ServerToAgent
	if err = proto.Unmarshal(raw[1:], &reply); err != nil {
		t.Fatal(err)
	}
	if string(reply.InstanceUid) != string(msg.InstanceUid) || reply.Capabilities != serverCapabilities {
		t.Fatal("wrong UID or unimplemented server capabilities advertised")
	}
	return &reply
}

func wireRequireFullState(t *testing.T, reply *protobufs.ServerToAgent) {
	t.Helper()
	if reply.Flags&uint64(protobufs.ServerToAgentFlags_ServerToAgentFlags_ReportFullState) == 0 {
		t.Fatal("missing ReportFullState flag")
	}
}

func wireRequireClosed(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	_, _, err := conn.ReadMessage()
	if err == nil {
		t.Fatal("expected socket closure")
	}
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		t.Fatal("socket still open after invalidation/replacement")
	}
	_ = conn.Close()
}
