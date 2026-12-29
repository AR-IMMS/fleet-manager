package opamp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/session"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"github.com/gorilla/websocket"
	"github.com/open-telemetry/opamp-go/protobufs"
	"github.com/open-telemetry/opamp-go/server/types"
)

const serverCapabilities = uint64(
	protobufs.ServerCapabilities_ServerCapabilities_AcceptsStatus |
		protobufs.ServerCapabilities_ServerCapabilities_OffersRemoteConfig |
		protobufs.ServerCapabilities_ServerCapabilities_AcceptsEffectiveConfig,
)

var serverCustomCapabilities = []string{"io.arimms.snapshot.v1", "io.arimms.diagnostics.v1"}

// ConnectionAuthenticator is the delivery-owned authentication dependency.
// Implementations must honor cancellation and return safe application error classifications.
type ConnectionAuthenticator interface {
	Execute(context.Context, string) (domain.Principal, error)
}

// SupervisorSessionAuthorizer is the delivery-owned session authorization dependency.
type SupervisorSessionAuthorizer interface {
	Execute(context.Context, domain.Principal, []byte) error
}

// CallbackAdapter translates OpAMP connection callbacks into application operations.
//
// It contains no Fleet registration or approval policy. The authenticator
// resolves connection authorization through its injected identity verifier.
type CallbackAdapter struct {
	authenticator ConnectionAuthenticator
	authorizer    SupervisorSessionAuthorizer
	logger        *slog.Logger
	registry      *session.Registry
}

// NewCallbackAdapter constructs an OpAMP callback adapter.
//
// Dependencies are mandatory so that missing authentication or logging wiring
// causes startup to fail rather than silently changing connection behavior.
func NewCallbackAdapter(
	authenticator ConnectionAuthenticator,
	authorizer SupervisorSessionAuthorizer,
	logger *slog.Logger,
) (*CallbackAdapter, error) {
	if authenticator == nil || (reflect.ValueOf(authenticator).Kind() == reflect.Pointer && reflect.ValueOf(authenticator).IsNil()) {
		return nil, fmt.Errorf("authenticator is required")
	}

	if logger == nil {
		return nil, fmt.Errorf("logger is required")
	}
	if authorizer == nil || (reflect.ValueOf(authorizer).Kind() == reflect.Pointer && reflect.ValueOf(authorizer).IsNil()) {
		return nil, fmt.Errorf("session authorizer is required")
	}

	return &CallbackAdapter{
		authenticator: authenticator,
		authorizer:    authorizer,
		logger:        logger,
		registry:      session.NewRegistry(),
	}, nil
}

// Callbacks returns the SDK entry points owned by this adapter.
//
// Authentication occurs before the SDK accepts the protocol connection.
func (h *CallbackAdapter) Callbacks() types.Callbacks {
	return types.Callbacks{
		OnConnecting: h.onConnecting,
	}
}

// onConnecting authenticates an incoming request before admitting its connection.
//
// Credentials and raw verifier errors are intentionally excluded from responses
// and logs. A temporary verification failure must not admit an unknown identity.
func (h *CallbackAdapter) onConnecting(r *http.Request) types.ConnectionResponse {
	credential, ok := bearerCredential(r.Header)
	if !ok {
		return unauthorized()
	}

	principal, err := h.authenticator.Execute(r.Context(), credential)
	if err != nil {
		if errors.Is(err, port.ErrUnauthenticated) {
			return unauthorized()
		}

		h.logger.WarnContext(
			r.Context(),
			"OpAMP connection rejected: identity verification unavailable",
		)

		return types.ConnectionResponse{
			Accept:         false,
			HTTPStatusCode: http.StatusServiceUnavailable,
		}
	}

	return types.ConnectionResponse{
		Accept:              true,
		ConnectionCallbacks: h.connectionCallbacks(principal),
	}
}

// connectionCallbacks creates handlers bound to one authenticated identity.
//
// The principal is captured directly rather than recovered from client-reported
// metadata. A socket becomes the current owner only after UID authorization.
func (h *CallbackAdapter) connectionCallbacks(
	principal domain.Principal,
) types.ConnectionCallbacks {
	logger := h.logger.With("agent_id", principal.AgentID().String())
	var lease *session.Lease
	closeConn := func(conn types.Connection) {
		h.registry.Close(lease, time.Now().UTC())
		if err := conn.Disconnect(); err != nil {
			logger.Debug("OpAMP connection close returned an error")
		}
	}

	return types.ConnectionCallbacks{
		OnConnected: func(ctx context.Context, conn types.Connection) {
			lease = h.registry.Open(principal, func() {
				if err := conn.Disconnect(); err != nil {
					logger.Debug("OpAMP connection close returned an error")
				}
			})
			if lease == nil {
				closeConn(conn)
				return
			}
			logger.InfoContext(ctx, "OpAMP connection established")
		},

		OnMessage: func(
			ctx context.Context,
			conn types.Connection,
			message *protobufs.AgentToServer,
		) *protobufs.ServerToAgent {
			if lease == nil || ctx.Err() != nil {
				closeConn(conn)
				return nil
			}
			// OpAMP instance identifiers contain exactly 16 bytes. An invalid
			// identifier cannot be used to correlate a protocol response.
			if message == nil || len(message.InstanceUid) != 16 {
				logger.WarnContext(ctx, "OpAMP message rejected: invalid instance UID")

				closeConn(conn)

				return nil
			}
			if err := h.authorizer.Execute(ctx, principal, message.InstanceUid); err != nil {
				if errors.Is(err, domain.ErrUIDConflict) || errors.Is(err, domain.ErrSessionUnauthorized) {
					logger.WarnContext(ctx, "OpAMP message rejected: identity binding or authorization conflict")
				} else {
					logger.WarnContext(ctx, "OpAMP message rejected: identity store unavailable")
				}
				closeConn(conn)
				return nil
			}

			uidCopy := append([]byte(nil), message.InstanceUid...)
			h.registry.BindRemoteConfigSender(lease, func(sendCtx context.Context, cfgHash, rawYAML []byte) error {
				return conn.Send(sendCtx, &protobufs.ServerToAgent{
					InstanceUid:  uidCopy,
					Capabilities: serverCapabilities,
					RemoteConfig: &protobufs.AgentRemoteConfig{
						Config: &protobufs.AgentConfigMap{
							ConfigMap: map[string]*protobufs.AgentConfigObject{
								"": {
									Body:        append([]byte(nil), rawYAML...),
									ContentType: "text/yaml",
								},
							},
						},
						ConfigHash: append([]byte(nil), cfgHash...),
					},
				})
			})
			h.registry.BindCustomMessageSender(lease, func(sendCtx context.Context, capability, msgType string, data []byte) error {
				return conn.Send(sendCtx, &protobufs.ServerToAgent{
					InstanceUid:  uidCopy,
					Capabilities: serverCapabilities,
					CustomMessage: &protobufs.CustomMessage{
						Capability: capability,
						Type:       msgType,
						Data:       append([]byte(nil), data...),
					},
				})
			})
			h.registry.BindCommandSender(lease, func(sendCtx context.Context) error {
				return conn.Send(sendCtx, &protobufs.ServerToAgent{
					InstanceUid:  uidCopy,
					Capabilities: serverCapabilities,
					Command: &protobufs.ServerToAgentCommand{
						Type: protobufs.CommandType_CommandType_Restart,
					},
				})
			})
			if ctx.Err() != nil || !h.registry.Accept(lease, time.Now().UTC()) {
				closeConn(conn)
				return nil
			}
			if message.CustomCapabilities != nil {
				h.registry.UpdateCustomCapabilities(lease, message.CustomCapabilities.GetCapabilities())
			}
			if message.CustomMessage != nil {
				h.registry.DeliverCustomMessage(
					lease,
					message.CustomMessage.GetCapability(),
					message.CustomMessage.GetType(),
					message.CustomMessage.GetData(),
				)
			}
			result := h.registry.ObserveReportContext(ctx, lease, normalizeReport(message), time.Now().UTC())
			if !result.Accepted {
				closeConn(conn)
				return nil
			}
			response := &protobufs.ServerToAgent{
				InstanceUid:  append([]byte(nil), message.InstanceUid...),
				Capabilities: serverCapabilities,
			}
			if result.RequestFullState || message.SequenceNum == 0 || message.CustomCapabilities != nil {
				response.CustomCapabilities = &protobufs.CustomCapabilities{
					Capabilities: append([]string(nil), serverCustomCapabilities...),
				}
			}
			if result.RequestFullState {
				response.Flags |= uint64(protobufs.ServerToAgentFlags_ServerToAgentFlags_ReportFullState)
			}
			if result.RequestAvailableComponents {
				response.Flags |= uint64(protobufs.ServerToAgentFlags_ServerToAgentFlags_ReportAvailableComponents)
			}
			return response
		},

		OnConnectionClose: func(_ types.Connection) {
			h.registry.Close(lease, time.Now().UTC())
			logger.Info("OpAMP connection closed")
		},

		OnReadMessageError: func(
			_ types.Connection,
			_ int,
			_ []byte,
			err error,
		) {
			if isExpectedOpAMPReadClose(err) {
				logger.Debug("OpAMP connection read closed")
				return
			}
			// Raw message bytes and parser errors may contain sensitive input.
			logger.Warn("OpAMP message could not be decoded")
		},

		OnMessageResponseError: func(
			_ types.Connection,
			_ *protobufs.ServerToAgent,
			_ error,
		) {
			logger.Warn("OpAMP response could not be sent")
		},
	}
}

// bearerCredential accepts exactly one Authorization header with a Bearer token.
//
// It rejects ambiguous or whitespace-separated credentials. Credential validity
// remains the identity verifier's responsibility.
func bearerCredential(header http.Header) (string, bool) {
	values := header.Values("Authorization")
	if len(values) != 1 {
		return "", false
	}

	parts := strings.Fields(values[0])
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return "", false
	}

	if strings.Contains(parts[1], ",") {
		return "", false
	}

	return parts[1], true
}

func isExpectedOpAMPReadClose(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, net.ErrClosed) ||
		errors.Is(err, context.Canceled) {
		return true
	}
	return websocket.IsCloseError(
		err,
		websocket.CloseNormalClosure,
		websocket.CloseGoingAway,
		websocket.CloseNoStatusReceived,
		websocket.CloseAbnormalClosure,
	)
}

// unauthorized returns the same response for missing and rejected credentials.
//
// A uniform response avoids revealing whether a particular installation exists.
func unauthorized() types.ConnectionResponse {
	return types.ConnectionResponse{
		Accept:         false,
		HTTPStatusCode: http.StatusUnauthorized,
		HTTPResponseHeader: map[string]string{
			"WWW-Authenticate": "Bearer",
		},
	}
}

// Sessions exposes process-local evidence and exact-enrollment invalidation.
func (h *CallbackAdapter) Sessions() *session.Registry { return h.registry }
