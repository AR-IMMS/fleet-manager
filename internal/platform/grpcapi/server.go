package grpcapi

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

const (
	defaultMaxMessageBytes = 1 << 20
	requestIDMetadataKey   = "x-request-id"
)

var (
	// ErrServe means the gRPC listener stopped without a shutdown request.
	ErrServe = errors.New("gRPC server stopped unexpectedly")

	// ErrShutdown means graceful gRPC shutdown did not complete before deadline.
	ErrShutdown = errors.New("gRPC server shutdown failed")
)

type corePrincipalKey struct{}

// CorePrincipalFromContext returns the verified Core mTLS CommonName.
func CorePrincipalFromContext(ctx context.Context) (string, bool) {
	if ctx == nil {
		return "", false
	}
	cn, ok := ctx.Value(corePrincipalKey{}).(string)
	return cn, ok && cn != ""
}

// ServerOptions configures the mandatory mTLS gRPC server for Core callers.
type ServerOptions struct {
	ListenAddress   string
	TLSCertFile     string
	TLSKeyFile      string
	ClientCAFile    string
	AllowedCoreCN   string
	MaxRecvMsgBytes int
	MaxSendMsgBytes int
}

// Validate enforces mTLS and bounded message size invariants.
func (o ServerOptions) Validate() error {
	_, port, err := net.SplitHostPort(o.ListenAddress)
	if err != nil {
		return fmt.Errorf("invalid gRPC listen address")
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 0 || portNumber > 65535 {
		return fmt.Errorf("gRPC port must be between 0 and 65535")
	}
	if o.TLSCertFile == "" || o.TLSKeyFile == "" || o.ClientCAFile == "" {
		return fmt.Errorf("gRPC server requires TLS certificate, key, and client CA")
	}
	if strings.TrimSpace(o.AllowedCoreCN) == "" || strings.TrimSpace(o.AllowedCoreCN) != o.AllowedCoreCN {
		return fmt.Errorf("gRPC server requires an exact allowed Core client CN")
	}
	if o.MaxRecvMsgBytes < 0 || o.MaxSendMsgBytes < 0 {
		return fmt.Errorf("gRPC message limits must be non-negative")
	}
	return nil
}

// Server owns one mTLS gRPC listener and serving goroutine.
type Server struct {
	options  ServerOptions
	server   *grpc.Server
	listener net.Listener
	started  bool

	done         chan struct{}
	errors       chan error
	shutdownOnce sync.Once
	shutdownErr  error
	mu           sync.Mutex
	stopping     bool
}

// Service binds a gRPC service implementation onto a registrar.
type Service interface {
	Register(grpc.ServiceRegistrar)
}

// ServiceFunc adapts a registration callback into a Service.
type ServiceFunc func(grpc.ServiceRegistrar)

// Register invokes the underlying registration callback.
func (f ServiceFunc) Register(registrar grpc.ServiceRegistrar) {
	f(registrar)
}

// NewServer constructs a bounded mTLS gRPC server without opening a socket.
func NewServer(cfg ServerOptions, services ...Service) (*Server, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if len(services) == 0 {
		return nil, fmt.Errorf("at least one gRPC service is required")
	}
	for _, svc := range services {
		if svc == nil {
			return nil, fmt.Errorf("gRPC service must not be nil")
		}
	}
	cert, err := tls.LoadX509KeyPair(cfg.TLSCertFile, cfg.TLSKeyFile)
	if err != nil {
		return nil, fmt.Errorf("load gRPC TLS certificate")
	}
	caPEM, err := os.ReadFile(cfg.ClientCAFile)
	if err != nil {
		return nil, fmt.Errorf("load gRPC client CA")
	}
	clientCAs := x509.NewCertPool()
	if !clientCAs.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("gRPC client CA contains no usable certificates")
	}
	tlsConfig := &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{cert},
		ClientCAs:    clientCAs,
		ClientAuth:   tls.RequireAndVerifyClientCert,
	}

	requestIDInterceptor, err := RequestIDUnaryInterceptor(RequestIDOptions{
		MetadataKey:  requestIDMetadataKey,
		InvalidInput: ReplaceInvalid,
		ReturnHeader: true,
		Validate: func(value string) error {
			if len(value) > 128 {
				return errors.New("request ID exceeds max length")
			}
			return nil
		},
		Generate: func() (string, error) {
			return uuid.NewString(), nil
		},
	})
	if err != nil {
		return nil, fmt.Errorf("initialize gRPC request ID interceptor: %w", err)
	}

	maxRecv := cfg.MaxRecvMsgBytes
	if maxRecv == 0 {
		maxRecv = defaultMaxMessageBytes
	}
	maxSend := cfg.MaxSendMsgBytes
	if maxSend == 0 {
		maxSend = defaultMaxMessageBytes
	}

	grpcServer := grpc.NewServer(
		grpc.Creds(credentials.NewTLS(tlsConfig)),
		grpc.MaxRecvMsgSize(maxRecv),
		grpc.MaxSendMsgSize(maxSend),
		grpc.ChainUnaryInterceptor(
			requestIDInterceptor,
			coreAuthUnaryInterceptor(cfg.AllowedCoreCN),
			actorMetadataUnaryInterceptor(DefaultMutatingMethods()),
		),
	)
	for _, svc := range services {
		svc.Register(grpcServer)
	}

	return &Server{
		options: cfg,
		server:  grpcServer,
		done:    make(chan struct{}),
		errors:  make(chan error, 1),
	}, nil
}

func coreAuthUnaryInterceptor(allowedCN string) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		p, ok := peer.FromContext(ctx)
		if !ok || p.AuthInfo == nil {
			return nil, status.Error(codes.Unauthenticated, "client certificate authentication required")
		}
		tlsInfo, ok := p.AuthInfo.(credentials.TLSInfo)
		if !ok || len(tlsInfo.State.VerifiedChains) == 0 || len(tlsInfo.State.PeerCertificates) == 0 {
			return nil, status.Error(codes.Unauthenticated, "verified client certificate required")
		}
		cn := tlsInfo.State.PeerCertificates[0].Subject.CommonName
		if cn != allowedCN {
			return nil, status.Error(codes.PermissionDenied, "client certificate identity is not authorized")
		}
		return next(context.WithValue(ctx, corePrincipalKey{}, cn), req)
	}
}

// Start binds synchronously and begins serving requests.
func (s *Server) Start(ctx context.Context) error {
	if s.started {
		return fmt.Errorf("gRPC server already started")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", s.options.ListenAddress)
	if err != nil {
		return fmt.Errorf("bind gRPC listener: %w", err)
	}
	s.listener = listener
	s.started = true
	go s.serve()
	return nil
}

// Addr returns the bound listener address after Start.
func (s *Server) Addr() net.Addr {
	if s.listener == nil {
		return nil
	}
	return s.listener.Addr()
}

// Errors reports unexpected serving failure after startup.
func (s *Server) Errors() <-chan error {
	return s.errors
}

// Shutdown gracefully stops serving within ctx deadline, then forces stop if needed.
func (s *Server) Shutdown(ctx context.Context) error {
	if !s.started {
		return nil
	}
	s.shutdownOnce.Do(func() {
		s.mu.Lock()
		s.stopping = true
		s.mu.Unlock()

		gracefulDone := make(chan struct{})
		go func() {
			defer close(gracefulDone)
			s.server.GracefulStop()
		}()
		select {
		case <-gracefulDone:
		case <-ctx.Done():
			s.server.Stop()
			<-gracefulDone
			s.shutdownErr = errors.Join(ErrShutdown, ctx.Err())
		}
		<-s.done
	})
	return s.shutdownErr
}

func (s *Server) serve() {
	defer close(s.done)
	defer close(s.errors)
	err := s.server.Serve(s.listener)
	s.mu.Lock()
	stopping := s.stopping
	s.mu.Unlock()
	if err != nil && !stopping {
		s.errors <- ErrServe
	}
}
