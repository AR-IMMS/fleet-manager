package agent

import (
	"context"
	"crypto/sha256"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/cmd/fleet-sim/internal/bootstrap"
	"github.com/AR-IMMS/fleet-manager/cmd/fleet-sim/internal/chaos"
	"github.com/AR-IMMS/fleet-manager/cmd/fleet-sim/internal/profile"
	"github.com/open-telemetry/opamp-go/protobufs"
	"github.com/open-telemetry/opamp-go/server"
	servertypes "github.com/open-telemetry/opamp-go/server/types"
)

func TestSimulatedAgentConvergesRemoteConfigAndHandlesRestart(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var mu sync.Mutex
	var conn servertypes.Connection
	var gotAuth string
	var gotApplied bool
	var gotEffective bool
	var firstStartNano uint64
	var restartedStartNano uint64

	doneCh := make(chan struct{}, 2)
	cfgYAML := []byte("receivers:\n  host_metrics:\n    collection_interval: 15s\n")
	cfgSum := sha256.Sum256(cfgYAML)

	srv := server.New(noopServerLogger{})
	attach, connCtx, err := srv.Attach(server.Settings{
		Callbacks: servertypes.Callbacks{
			OnConnecting: func(r *http.Request) servertypes.ConnectionResponse {
				mu.Lock()
				gotAuth = r.Header.Get("Authorization")
				mu.Unlock()
				return servertypes.ConnectionResponse{
					Accept: true,
					ConnectionCallbacks: servertypes.ConnectionCallbacks{
						OnConnected: func(_ context.Context, c servertypes.Connection) {
							mu.Lock()
							conn = c
							mu.Unlock()
						},
						OnMessage: func(_ context.Context, c servertypes.Connection, msg *protobufs.AgentToServer) *protobufs.ServerToAgent {
							mu.Lock()
							defer mu.Unlock()
							if h := msg.GetHealth(); h != nil && h.GetHealthy() {
								if firstStartNano == 0 {
									firstStartNano = h.GetStartTimeUnixNano()
									_ = c.Send(ctx, &protobufs.ServerToAgent{
										InstanceUid: msg.GetInstanceUid(),
										RemoteConfig: &protobufs.AgentRemoteConfig{
											ConfigHash: cfgSum[:],
											Config: &protobufs.AgentConfigMap{
												ConfigMap: map[string]*protobufs.AgentConfigObject{
													"": {Body: cfgYAML, ContentType: "text/yaml"},
												},
											},
										},
									})
								} else if h.GetStartTimeUnixNano() > firstStartNano {
									restartedStartNano = h.GetStartTimeUnixNano()
									select {
									case doneCh <- struct{}{}:
									default:
									}
								}
							}
							if eff := msg.GetEffectiveConfig(); eff != nil && len(eff.GetConfigMap().GetConfigMap()) > 0 {
								gotEffective = true
							}
							if st := msg.GetRemoteConfigStatus(); st != nil && st.GetStatus() == protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED {
								gotApplied = true
								_ = c.Send(ctx, &protobufs.ServerToAgent{
									InstanceUid: msg.GetInstanceUid(),
									Command: &protobufs.ServerToAgentCommand{
										Type: protobufs.CommandType_CommandType_Restart,
									},
								})
							}
							return &protobufs.ServerToAgent{
								InstanceUid: msg.GetInstanceUid(),
								Capabilities: uint64(
									protobufs.ServerCapabilities_ServerCapabilities_AcceptsStatus |
										protobufs.ServerCapabilities_ServerCapabilities_OffersRemoteConfig |
										protobufs.ServerCapabilities_ServerCapabilities_AcceptsEffectiveConfig,
								),
							}
						},
					},
				}
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	httpSrv := httptest.NewUnstartedServer(http.HandlerFunc(attach))
	httpSrv.Config.ConnContext = connCtx
	httpSrv.Start()
	defer httpSrv.Close()
	wsURL := "ws" + strings.TrimPrefix(httpSrv.URL, "http")

	var hookBody []byte
	ag, err := New(Config{
		Node: bootstrap.EnrolledNode{
			AgentID:       "11111111-1111-4111-8111-111111111111",
			NodeID:        "node-1",
			OpAMPToken:    "bearer-opamp-test",
			OpAMPEndpoint: wsURL,
			Profile:       profile.Generate(0, profile.PresetLinuxOnly, nil),
		},
		ApplyDelayMin: 5 * time.Millisecond,
		ApplyDelayMax: 10 * time.Millisecond,
		OnRemoteConfigApplied: func(raw []byte) {
			mu.Lock()
			hookBody = append([]byte(nil), raw...)
			mu.Unlock()
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := ag.Start(ctx); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	defer func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer stopCancel()
		_ = ag.Stop(stopCtx)
	}()

	select {
	case <-doneCh:
	case <-ctx.Done():
		t.Fatalf("timed out waiting for RemoteConfig convergence and Restart verification")
	}

	mu.Lock()
	defer mu.Unlock()
	if gotAuth != "Bearer bearer-opamp-test" {
		t.Fatalf("Authorization header = %q, want Bearer bearer-opamp-test", gotAuth)
	}
	if conn == nil || !gotApplied || !gotEffective {
		t.Fatalf("expected APPLIED & EffectiveConfig, got applied=%v effective=%v", gotApplied, gotEffective)
	}
	if string(hookBody) != string(cfgYAML) {
		t.Fatalf("OnRemoteConfigApplied body = %q, want %q", string(hookBody), string(cfgYAML))
	}
	if restartedStartNano <= firstStartNano {
		t.Fatalf("expected StartTimeUnixNano to increase after restart (%d <= %d)", restartedStartNano, firstStartNano)
	}
	if ag.AppliedCount() != 1 || ag.RestartCount() != 1 {
		t.Fatalf("applied=%d restarted=%d, want 1/1", ag.AppliedCount(), ag.RestartCount())
	}
}

type noopServerLogger struct{}

func (noopServerLogger) Debugf(context.Context, string, ...any) {}
func (noopServerLogger) Errorf(context.Context, string, ...any) {}

func TestSimulatedAgentChaosFailRateAndDrift(t *testing.T) {
	t.Run("fail-rate 1.0 reports FAILED without applying", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		failedCh := make(chan string, 1)
		cfgYAML := []byte("receivers:\n  nop:\n")
		cfgSum := sha256.Sum256(cfgYAML)

		srv := server.New(noopServerLogger{})
		attach, connCtx, err := srv.Attach(server.Settings{
			Callbacks: servertypes.Callbacks{
				OnConnecting: func(_ *http.Request) servertypes.ConnectionResponse {
					var sent bool
					return servertypes.ConnectionResponse{
						Accept: true,
						ConnectionCallbacks: servertypes.ConnectionCallbacks{
							OnMessage: func(_ context.Context, c servertypes.Connection, msg *protobufs.AgentToServer) *protobufs.ServerToAgent {
								if !sent && msg.GetHealth() != nil {
									sent = true
									_ = c.Send(ctx, &protobufs.ServerToAgent{
										InstanceUid: msg.GetInstanceUid(),
										RemoteConfig: &protobufs.AgentRemoteConfig{
											ConfigHash: cfgSum[:],
											Config: &protobufs.AgentConfigMap{
												ConfigMap: map[string]*protobufs.AgentConfigObject{
													"": {Body: cfgYAML, ContentType: "text/yaml"},
												},
											},
										},
									})
								}
								if st := msg.GetRemoteConfigStatus(); st != nil && st.GetStatus() == protobufs.RemoteConfigStatuses_RemoteConfigStatuses_FAILED {
									select {
									case failedCh <- st.GetErrorMessage():
									default:
									}
								}
								return &protobufs.ServerToAgent{
									InstanceUid: msg.GetInstanceUid(),
									Capabilities: uint64(
										protobufs.ServerCapabilities_ServerCapabilities_AcceptsStatus |
											protobufs.ServerCapabilities_ServerCapabilities_OffersRemoteConfig,
									),
								}
							},
						},
					}
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		httpSrv := httptest.NewUnstartedServer(http.HandlerFunc(attach))
		httpSrv.Config.ConnContext = connCtx
		httpSrv.Start()
		defer httpSrv.Close()

		var hookCalled bool
		ag, err := New(Config{
			Node: bootstrap.EnrolledNode{
				AgentID:       "11111111-1111-4111-8111-111111111112",
				NodeID:        "node-fail",
				OpAMPToken:    "bearer-opamp-fail",
				OpAMPEndpoint: "ws" + strings.TrimPrefix(httpSrv.URL, "http"),
				Profile:       profile.Generate(0, profile.PresetLinuxOnly, nil),
			},
			Chaos: chaos.Config{FailRate: 1.0},
			OnRemoteConfigApplied: func([]byte) {
				hookCalled = true
			},
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := ag.Start(ctx); err != nil {
			t.Fatal(err)
		}
		defer func() {
			stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer stopCancel()
			_ = ag.Stop(stopCtx)
		}()

		select {
		case msg := <-failedCh:
			if msg == "" {
				t.Fatal("expected non-empty chaos failure message")
			}
		case <-ctx.Done():
			t.Fatal("timed out waiting for FAILED status")
		}
		if hookCalled || ag.AppliedCount() != 0 || ag.FailedCount() != 1 {
			t.Fatalf("hookCalled=%v applied=%d failed=%d", hookCalled, ag.AppliedCount(), ag.FailedCount())
		}
	})

	t.Run("drift-interval mutates effective config", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		driftCh := make(chan string, 1)
		cfgYAML := []byte("receivers:\n  nop:\n")
		cfgSum := sha256.Sum256(cfgYAML)

		srv := server.New(noopServerLogger{})
		attach, connCtx, err := srv.Attach(server.Settings{
			Callbacks: servertypes.Callbacks{
				OnConnecting: func(_ *http.Request) servertypes.ConnectionResponse {
					var sent bool
					return servertypes.ConnectionResponse{
						Accept: true,
						ConnectionCallbacks: servertypes.ConnectionCallbacks{
							OnMessage: func(_ context.Context, c servertypes.Connection, msg *protobufs.AgentToServer) *protobufs.ServerToAgent {
								if !sent && msg.GetHealth() != nil {
									sent = true
									_ = c.Send(ctx, &protobufs.ServerToAgent{
										InstanceUid: msg.GetInstanceUid(),
										RemoteConfig: &protobufs.AgentRemoteConfig{
											ConfigHash: cfgSum[:],
											Config: &protobufs.AgentConfigMap{
												ConfigMap: map[string]*protobufs.AgentConfigObject{
													"": {Body: cfgYAML, ContentType: "text/yaml"},
												},
											},
										},
									})
								}
								if eff := msg.GetEffectiveConfig(); eff != nil {
									if body := string(eff.GetConfigMap().GetConfigMap()[""].GetBody()); strings.Contains(body, "# chaos-drift-") {
										select {
										case driftCh <- body:
										default:
										}
									}
								}
								return &protobufs.ServerToAgent{
									InstanceUid: msg.GetInstanceUid(),
									Capabilities: uint64(
										protobufs.ServerCapabilities_ServerCapabilities_AcceptsStatus |
											protobufs.ServerCapabilities_ServerCapabilities_OffersRemoteConfig |
											protobufs.ServerCapabilities_ServerCapabilities_AcceptsEffectiveConfig,
									),
								}
							},
						},
					}
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		httpSrv := httptest.NewUnstartedServer(http.HandlerFunc(attach))
		httpSrv.Config.ConnContext = connCtx
		httpSrv.Start()
		defer httpSrv.Close()

		ag, err := New(Config{
			Node: bootstrap.EnrolledNode{
				AgentID:       "11111111-1111-4111-8111-111111111113",
				NodeID:        "node-drift",
				OpAMPToken:    "bearer-opamp-drift",
				OpAMPEndpoint: "ws" + strings.TrimPrefix(httpSrv.URL, "http"),
				Profile:       profile.Generate(0, profile.PresetLinuxOnly, nil),
			},
			Chaos:  chaos.Config{DriftInterval: 25 * time.Millisecond},
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := ag.Start(ctx); err != nil {
			t.Fatal(err)
		}
		defer func() {
			stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer stopCancel()
			_ = ag.Stop(stopCtx)
		}()

		select {
		case body := <-driftCh:
			if !strings.Contains(body, "# chaos-drift-") {
				t.Fatalf("unexpected drifted body %q", body)
			}
		case <-ctx.Done():
			t.Fatal("timed out waiting for chaos drift update")
		}
	})
}

func TestSimulatedAgentReportsEffectiveConfigAcrossUpdateAndRollback(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	cfgV1 := []byte("receivers:\n  host_metrics:\n    collection_interval: 15s\n")
	cfgV2 := []byte("receivers:\n  host_metrics:\n    collection_interval: 30s\n")
	sumV1 := sha256.Sum256(cfgV1)
	sumV2 := sha256.Sum256(cfgV2)

	var mu sync.Mutex
	var stage int
	var reportedEffective []string
	var appliedHooks []string
	doneCh := make(chan struct{}, 1)

	sendRemoteConfig := func(c servertypes.Connection, uid []byte, sum [32]byte, body []byte) {
		_ = c.Send(ctx, &protobufs.ServerToAgent{
			InstanceUid: uid,
			RemoteConfig: &protobufs.AgentRemoteConfig{
				ConfigHash: sum[:],
				Config: &protobufs.AgentConfigMap{
					ConfigMap: map[string]*protobufs.AgentConfigObject{
						"": {Body: body, ContentType: "text/yaml"},
					},
				},
			},
		})
	}

	srv := server.New(noopServerLogger{})
	attach, connCtx, err := srv.Attach(server.Settings{
		Callbacks: servertypes.Callbacks{
			OnConnecting: func(_ *http.Request) servertypes.ConnectionResponse {
				return servertypes.ConnectionResponse{
					Accept: true,
					ConnectionCallbacks: servertypes.ConnectionCallbacks{
						OnMessage: func(_ context.Context, c servertypes.Connection, msg *protobufs.AgentToServer) *protobufs.ServerToAgent {
							mu.Lock()
							defer mu.Unlock()
							if eff := msg.GetEffectiveConfig(); eff != nil {
								if obj := eff.GetConfigMap().GetConfigMap()[""]; obj != nil && len(obj.GetBody()) > 0 {
									reportedEffective = append(reportedEffective, string(obj.GetBody()))
								}
							}
							if msg.GetHealth() != nil && stage == 0 {
								stage = 1
								sendRemoteConfig(c, msg.GetInstanceUid(), sumV1, cfgV1)
							}
							if st := msg.GetRemoteConfigStatus(); st != nil && st.GetStatus() == protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED {
								switch stage {
								case 1:
									stage = 2
									sendRemoteConfig(c, msg.GetInstanceUid(), sumV2, cfgV2)
								case 2:
									stage = 3
									sendRemoteConfig(c, msg.GetInstanceUid(), sumV1, cfgV1)
								case 3:
									stage = 4
									select {
									case doneCh <- struct{}{}:
									default:
									}
								}
							}
							return &protobufs.ServerToAgent{
								InstanceUid: msg.GetInstanceUid(),
								Capabilities: uint64(
									protobufs.ServerCapabilities_ServerCapabilities_AcceptsStatus |
										protobufs.ServerCapabilities_ServerCapabilities_OffersRemoteConfig |
										protobufs.ServerCapabilities_ServerCapabilities_AcceptsEffectiveConfig,
								),
							}
						},
					},
				}
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	httpSrv := httptest.NewUnstartedServer(http.HandlerFunc(attach))
	httpSrv.Config.ConnContext = connCtx
	httpSrv.Start()
	defer httpSrv.Close()

	ag, err := New(Config{
		Node: bootstrap.EnrolledNode{
			AgentID:       "11111111-1111-4111-8111-111111111114",
			NodeID:        "node-rollback",
			OpAMPToken:    "bearer-opamp-rb",
			OpAMPEndpoint: "ws" + strings.TrimPrefix(httpSrv.URL, "http"),
			Profile:       profile.Generate(0, profile.PresetLinuxOnly, nil),
		},
		ApplyDelayMin: 5 * time.Millisecond,
		ApplyDelayMax: 10 * time.Millisecond,
		OnRemoteConfigApplied: func(raw []byte) {
			mu.Lock()
			appliedHooks = append(appliedHooks, string(raw))
			mu.Unlock()
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := ag.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer stopCancel()
		_ = ag.Stop(stopCtx)
	}()

	select {
	case <-doneCh:
	case <-ctx.Done():
		t.Fatalf("timed out waiting for v1 -> v2 -> v1 rollback convergence")
	}

	eff, err := ag.getEffectiveConfig(ctx)
	if err != nil {
		t.Fatalf("getEffectiveConfig() error = %v", err)
	}
	if got := string(eff.GetConfigMap().GetConfigMap()[""].GetBody()); got != string(cfgV1) {
		t.Fatalf("final EffectiveConfig = %q, want rollback v1 %q", got, string(cfgV1))
	}

	mu.Lock()
	defer mu.Unlock()
	if len(appliedHooks) != 3 || appliedHooks[0] != string(cfgV1) || appliedHooks[1] != string(cfgV2) || appliedHooks[2] != string(cfgV1) {
		t.Fatalf("unexpected OnRemoteConfigApplied sequence: %q", appliedHooks)
	}
	if len(reportedEffective) < 3 || reportedEffective[len(reportedEffective)-1] != string(cfgV1) {
		t.Fatalf("unexpected server-reported EffectiveConfig sequence: %q", reportedEffective)
	}
}
