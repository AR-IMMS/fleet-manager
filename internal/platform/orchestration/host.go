package orchestration

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	restate "github.com/restatedev/sdk-go"
	sdkserver "github.com/restatedev/sdk-go/server"
)

// Host owns a dedicated HTTP/2 endpoint. It is constructed and started once by
// composition; shutdown precedes database cleanup. Readiness is local only.
type Host struct {
	config    Config
	server    *http.Server
	listener  net.Listener
	errors    chan error
	listening atomic.Bool
}

// NewHost validates explicit native definitions and constructs the SDK handler.
// No custom registry is needed: composition supplies a fixed definition list.
func NewHost(cfg Config, logger *slog.Logger, definitions ...restate.ServiceDefinition) (*Host, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if !cfg.Enabled || logger == nil || len(definitions) == 0 {
		return nil, fmt.Errorf("enabled Restate host, logger and definitions required")
	}
	sdk := sdkserver.NewRestate().WithLogger(logger.Handler(), true)
	if len(cfg.IdentityKeys) > 0 {
		sdk.WithIdentityV1(cfg.IdentityKeys...)
	}
	seen := map[string]bool{}
	for _, definition := range definitions {
		if definition == nil || definition.Name() == "" || seen[definition.Name()] || len(definition.Handlers()) == 0 {
			return nil, fmt.Errorf("invalid or duplicate Restate definition")
		}
		seen[definition.Name()] = true
		sdk.Bind(definition)
	}
	handler, err := sdk.Handler()
	if err != nil {
		return nil, fmt.Errorf("construct Restate endpoint: %w", err)
	}
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	return &Host{config: cfg, server: &http.Server{Handler: handler, Protocols: protocols, ReadHeaderTimeout: 5 * time.Second}, errors: make(chan error, 1)}, nil
}

// Start binds synchronously so startup failures are visible to composition.
func (h *Host) Start(ctx context.Context) error {
	if h.listener != nil {
		return fmt.Errorf("restate host already started")
	}
	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", h.config.ListenAddress)
	if err != nil {
		return err
	}
	h.listener = listener
	h.listening.Store(true)
	go func() {
		defer close(h.errors)
		err := h.server.Serve(listener)
		h.listening.Store(false)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			h.errors <- err
		}
	}()
	return nil
}

// Errors reports unexpected listener failure to the application lifecycle.
func (h *Host) Errors() <-chan error { return h.errors }

// IsListening reports local listener health, not deployment registration.
func (h *Host) IsListening() bool { return h.listening.Load() }

// Shutdown drains HTTP/2 requests within both the local and application budget.
// A forced close terminates connections when graceful draining fails.
func (h *Host) Shutdown(ctx context.Context) error {
	h.listening.Store(false)
	drain, cancel := context.WithTimeout(ctx, h.config.ShutdownTimeout)
	defer cancel()
	if err := h.server.Shutdown(drain); err != nil {
		return errors.Join(err, h.server.Close())
	}
	return nil
}
