package grpcapi

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/platform/testutil/pki"
	"github.com/AR-IMMS/fleet-manager/internal/shared/correlation"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func TestServerMTLSAuthenticationAuthorizationAndRequestID(t *testing.T) {
	certs := pki.New(t)
	var observedCN string
	var observedRequestID string

	server, err := NewServer(ServerOptions{
		ListenAddress: "127.0.0.1:0",
		TLSCertFile:   certs.Server.CertFile,
		TLSKeyFile:    certs.Server.KeyFile,
		ClientCAFile:  certs.ClientCAFile,
		AllowedCoreCN: "fleet-core",
	}, ServiceFunc(func(registrar grpc.ServiceRegistrar) {
		healthpb.RegisterHealthServer(registrar, &capturingHealthServer{
			onCheck: func(ctx context.Context) {
				observedCN, _ = CorePrincipalFromContext(ctx)
				observedRequestID, _ = correlation.RequestIDFromContext(ctx)
			},
		})
	}))
	if err != nil {
		t.Fatalf("NewServer() error: %v", err)
	}
	if err := server.Start(context.Background()); err != nil {
		t.Fatalf("Start() error: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(ctx); err != nil {
			t.Errorf("Shutdown() error: %v", err)
		}
	})

	dial := func(t *testing.T, tlsCfg *tls.Config) *grpc.ClientConn {
		t.Helper()
		conn, dialErr := grpc.NewClient(
			server.Addr().String(),
			grpc.WithTransportCredentials(credentials.NewTLS(tlsCfg)),
		)
		if dialErr != nil {
			t.Fatalf("grpc.NewClient error: %v", dialErr)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return conn
	}

	// 1. Authorized Core client succeeds and receives x-request-id response header.
	coreConn := dial(t, certs.Client(&certs.Core))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ctx = metadata.NewOutgoingContext(ctx, metadata.Pairs("x-request-id", "req-core-123"))
	var respHeaders metadata.MD
	resp, err := healthpb.NewHealthClient(coreConn).Check(ctx, &healthpb.HealthCheckRequest{}, grpc.Header(&respHeaders))
	if err != nil {
		t.Fatalf("authorized Core check failed: %v", err)
	}
	if resp.Status != healthpb.HealthCheckResponse_SERVING {
		t.Fatalf("unexpected health status: %v", resp.Status)
	}
	if observedCN != "fleet-core" || observedRequestID != "req-core-123" {
		t.Fatalf("captured principal=%q requestID=%q", observedCN, observedRequestID)
	}
	if got := respHeaders.Get("x-request-id"); len(got) != 1 || got[0] != "req-core-123" {
		t.Fatalf("unexpected response metadata x-request-id=%v", got)
	}

	// 2. Valid Ingress client cert (trusted CA, wrong CN) is rejected with PermissionDenied.
	ingressConn := dial(t, certs.Client(&certs.Ingress))
	_, err = healthpb.NewHealthClient(ingressConn).Check(ctx, &healthpb.HealthCheckRequest{})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("Ingress client code=%v, want PermissionDenied (err=%v)", status.Code(err), err)
	}

	// 3. Untrusted CA client cert fails TLS handshake (Unavailable / transport error).
	untrustedConn := dial(t, certs.Client(&certs.Untrusted))
	_, err = healthpb.NewHealthClient(untrustedConn).Check(ctx, &healthpb.HealthCheckRequest{})
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("untrusted CA client code=%v, want Unavailable (err=%v)", status.Code(err), err)
	}

	// 4. Missing client certificate fails mTLS handshake.
	noCertConn := dial(t, certs.Client(nil))
	_, err = healthpb.NewHealthClient(noCertConn).Check(ctx, &healthpb.HealthCheckRequest{})
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("missing client cert code=%v, want Unavailable (err=%v)", status.Code(err), err)
	}

	// 5. Wrong server hostname fails client TLS verification.
	wrongHostCfg := certs.Client(&certs.Core)
	wrongHostCfg.ServerName = "wrong-host.example.test"
	wrongHostConn := dial(t, wrongHostCfg)
	_, err = healthpb.NewHealthClient(wrongHostConn).Check(ctx, &healthpb.HealthCheckRequest{})
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("wrong server SAN code=%v, want Unavailable (err=%v)", status.Code(err), err)
	}
}

func TestServerOptionsValidateRejectsIncompleteTLS(t *testing.T) {
	certs := pki.New(t)
	if _, err := NewServer(ServerOptions{ListenAddress: "127.0.0.1:0"}, ServiceFunc(func(grpc.ServiceRegistrar) {})); err == nil {
		t.Fatal("expected missing TLS config to fail")
	}
	if _, err := NewServer(ServerOptions{
		ListenAddress: "127.0.0.1:0",
		TLSCertFile:   certs.Server.CertFile,
		TLSKeyFile:    certs.Server.KeyFile,
		ClientCAFile:  certs.ClientCAFile,
		AllowedCoreCN: "",
	}, ServiceFunc(func(grpc.ServiceRegistrar) {})); err == nil {
		t.Fatal("expected missing AllowedCoreCN to fail")
	}
	// Verify listener port is released cleanly after shutdown.
	server, err := NewServer(ServerOptions{
		ListenAddress: "127.0.0.1:0",
		TLSCertFile:   certs.Server.CertFile,
		TLSKeyFile:    certs.Server.KeyFile,
		ClientCAFile:  certs.ClientCAFile,
		AllowedCoreCN: "fleet-core",
	}, ServiceFunc(func(registrar grpc.ServiceRegistrar) {
		healthpb.RegisterHealthServer(registrar, health.NewServer())
	}))
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	addr := server.Addr().String()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		t.Fatal(err)
	}
	l, listenErr := net.Listen("tcp", addr)
	if listenErr != nil {
		t.Fatalf("port %s leaked after Shutdown: %v", addr, listenErr)
	}
	_ = l.Close()
	select {
	case serveErr, ok := <-server.Errors():
		if ok && !errors.Is(serveErr, nil) {
			t.Fatalf("unexpected serve error on clean shutdown: %v", serveErr)
		}
	default:
	}
}

type capturingHealthServer struct {
	healthpb.UnimplementedHealthServer
	onCheck func(context.Context)
}

func (s *capturingHealthServer) Check(ctx context.Context, _ *healthpb.HealthCheckRequest) (*healthpb.HealthCheckResponse, error) {
	if s.onCheck != nil {
		s.onCheck(ctx)
	}
	return &healthpb.HealthCheckResponse{Status: healthpb.HealthCheckResponse_SERVING}, nil
}
