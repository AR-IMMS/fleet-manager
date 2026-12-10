package bootstrap

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/AR-IMMS/fleet-manager/cmd/fleet-sim/internal/profile"
)

func TestCoreHTTPBootstrapperCreatesTopologyEnrollsAndUnlinks(t *testing.T) {
	var createdAssets atomic.Int32
	var createdInvites atomic.Int32
	var unlinkedAssoc atomic.Value

	coreSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-core-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/asset-topology/data-centers/default":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"id": "dc-1"}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/asset-topology/data-centers/dc-1/sites":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"id": "site-1"}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/asset-topology/sites/site-1/rooms":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"id": "room-1"}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/asset-topology/rooms/room-1/map":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"layout_revision": 0}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/asset-topology/rooms/room-1/racks":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"id": "rack-1"}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/asset-topology/assets":
			createdAssets.Add(1)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"id": "node-sim-1"}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/asset-topology/assets/node-sim-1/placement":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"ok": true}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/fleet/invitations":
			if r.Header.Get("Idempotency-Key") == "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			createdInvites.Add(1)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"invitation_id":    "inv-1",
					"invitation_token": "secret-invite-token",
					"node_id":          "node-sim-1",
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/fleet/asset-associations/fleet:inv-1/unlink":
			unlinkedAssoc.Store("fleet:inv-1")
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"operation_id": "op-1"}})
		default:
			t.Fatalf("unexpected Core request: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer coreSrv.Close()

	fleetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/enrollment/exchanges" {
			t.Fatalf("unexpected Fleet request: %s %s", r.Method, r.URL.Path)
		}
		var req exchangeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		if req.InvitationToken != "secret-invite-token" {
			t.Fatalf("unexpected invitation token %q", req.InvitationToken)
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"agent_id":       req.AgentID,
			"node_id":        "node-sim-1",
			"credential_id":  "cred-opamp-1",
			"credential":     "opamp-token-1",
			"opamp_endpoint": "ws://127.0.0.1:4320/v1/opamp",
			"otlp_credential": map[string]any{
				"credential_id":    "cred-otlp-1",
				"credential":       "otlp-token-1",
				"credential_scope": "otlp.write",
			},
		})
	}))
	defer fleetSrv.Close()

	bs, err := NewCoreHTTPBootstrapper(coreSrv.URL, "test-core-token", fleetSrv.URL, coreSrv.Client(), fleetSrv.Client())
	if err != nil {
		t.Fatal(err)
	}

	p := profile.Generate(0, profile.PresetLinuxOnly, nil)
	enrolled, err := bs.BootstrapNode(context.Background(), p, "")
	if err != nil {
		t.Fatalf("BootstrapNode() error = %v", err)
	}
	if createdAssets.Load() != 1 || createdInvites.Load() != 1 {
		t.Fatalf("assets=%d invites=%d, want 1/1", createdAssets.Load(), createdInvites.Load())
	}
	if enrolled.AssociationID != "fleet:inv-1" || enrolled.OpAMPToken != "opamp-token-1" || enrolled.OTLPToken != "otlp-token-1" {
		t.Fatalf("unexpected enrolled node: %+v", enrolled)
	}

	if err := bs.CleanupNode(context.Background(), enrolled); err != nil {
		t.Fatalf("CleanupNode() error = %v", err)
	}
	if got, _ := unlinkedAssoc.Load().(string); got != "fleet:inv-1" {
		t.Fatalf("unlinked association = %q, want fleet:inv-1", got)
	}
}

func TestCoreHTTPBootstrapperWithExplicitNodeIDSkipsTopologyCreation(t *testing.T) {
	coreSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/fleet/invitations" {
			t.Fatalf("explicit node ID should skip asset topology calls, got %s %s", r.Method, r.URL.Path)
		}
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["node_id"] != "existing-node-99" {
			t.Fatalf("node_id = %q, want existing-node-99", body["node_id"])
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"invitation_id":    "inv-99",
				"invitation_token": "token-99",
				"node_id":          "existing-node-99",
			},
		})
	}))
	defer coreSrv.Close()

	fleetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req exchangeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"agent_id":       req.AgentID,
			"node_id":        "existing-node-99",
			"credential_id":  "cred-99",
			"credential":     "opamp-99",
			"opamp_endpoint": "ws://127.0.0.1:4320/v1/opamp",
		})
	}))
	defer fleetSrv.Close()

	bs, err := NewCoreHTTPBootstrapper(coreSrv.URL, "test-core-token", fleetSrv.URL, coreSrv.Client(), fleetSrv.Client())
	if err != nil {
		t.Fatal(err)
	}

	enrolled, err := bs.BootstrapNode(context.Background(), profile.Generate(0, profile.PresetLinuxOnly, nil), "existing-node-99")
	if err != nil {
		t.Fatalf("BootstrapNode(explicit) error = %v", err)
	}
	if enrolled.NodeID != "existing-node-99" {
		t.Fatalf("NodeID = %q, want existing-node-99", enrolled.NodeID)
	}
}
