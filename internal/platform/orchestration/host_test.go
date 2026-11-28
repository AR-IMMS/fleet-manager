package orchestration

import (
	"context"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	sdk "github.com/restatedev/sdk-go"
)

// testDefinition is deliberately independent of Fleet business dependencies.
func testDefinition() sdk.ServiceDefinition {
	return sdk.NewService("HostProbe").Handler("Ping", sdk.NewServiceHandler(func(_ sdk.Context, in string) (string, error) { return in, nil }))
}

func TestHostLifecycle(t *testing.T) {
	cfg := Config{Enabled: true, ListenAddress: "127.0.0.1:0", AllowUnsignedRequests: true, ShutdownTimeout: time.Second}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	def := testDefinition()
	if _, err := NewHost(cfg, logger); err == nil {
		t.Fatal("empty definitions accepted")
	}
	if _, err := NewHost(cfg, logger, def, def); err == nil {
		t.Fatal("duplicate definitions accepted")
	}
	h, err := NewHost(cfg, logger, def)
	if err != nil {
		t.Fatal(err)
	}
	if h.IsListening() {
		t.Fatal("ready before start")
	}
	if err := h.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Shutdown(context.Background()) })
	if !h.IsListening() {
		t.Fatal("not ready after bind")
	}
	cfg.ListenAddress = h.listener.Addr().String()
	other, err := NewHost(cfg, logger, def)
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Start(context.Background()); err == nil {
		_ = other.Shutdown(context.Background())
		t.Fatal("duplicate bind succeeded")
	}
	conn, err := net.DialTimeout("tcp", cfg.ListenAddress, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if err := h.Start(context.Background()); err == nil {
		t.Fatal("second start accepted")
	}
	if err := h.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if h.IsListening() {
		t.Fatal("ready after shutdown")
	}
	select {
	case err := <-h.Errors():
		if err != nil {
			t.Fatalf("listener exited with an unexpected error: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("listener did not exit")
	}
}
