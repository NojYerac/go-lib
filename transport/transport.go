package transport

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/nojyerac/go-lib/log"
	libhttp "github.com/nojyerac/go-lib/transport/http"
	"github.com/sirupsen/logrus"
	"github.com/soheilhy/cmux"
	"google.golang.org/grpc"
)

const (
	defaultShutdownTimeout = 15 * time.Second
	forceStopTimeout       = time.Second
	readHeaderTimeout      = 10 * time.Second
)

type Configuration struct {
	NoTLS    bool   `config:"no_tls"`
	PubCert  string `config:"tls_public_cert" validate:"required_unless=NoTLS true"`
	PrivKey  string `config:"tls_private_key" validate:"required_unless=NoTLS true"`
	RootCA   string `config:"tls_root_ca"`
	Hostname string `config:"hostname" validate:"required,hostname_rfc1123"`
	Port     string `config:"port" validate:"required,numeric,min=1,max=65535"`
}

func NewConfiguration() *Configuration {
	return &Configuration{
		Hostname: "0.0.0.0",
		Port:     "80",
	}
}

type Server interface {
	Start(context.Context) error
}

type server struct {
	grpcServer      *grpc.Server
	httpServer      libhttp.Server
	listener        net.Listener
	shutdownTimeout time.Duration
}

func getListener(target string, config *Configuration) (net.Listener, error) {
	if config.NoTLS {
		return net.Listen("tcp", target)
	}
	cert, err := tls.LoadX509KeyPair(config.PubCert, config.PrivKey)
	if err != nil {
		return nil, err
	}
	return tls.Listen("tcp", target, &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	})
}

func NewServer(config *Configuration, opts ...Option) (Server, error) {
	target := net.JoinHostPort(config.Hostname, config.Port)
	listener, err := getListener(target, config)
	if err != nil {
		return nil, err
	}
	s := &server{
		listener:        listener,
		shutdownTimeout: defaultShutdownTimeout,
	}
	for _, applyOpt := range opts {
		applyOpt(s)
	}
	return s, nil
}

type Option func(s *server)

func WithHTTP(h libhttp.Server) Option {
	return func(s *server) {
		s.httpServer = h
	}
}

func WithGRPC(g *grpc.Server) Option {
	return func(s *server) {
		s.grpcServer = g
	}
}

func WithListener(l net.Listener) Option {
	return func(s *server) {
		s.listener = l
	}
}

// WithShutdownTimeout sets how long Start waits for in-flight requests before it
// closes their connections. The default is 15 seconds. A duration of zero or
// less keeps the default.
func WithShutdownTimeout(d time.Duration) Option {
	return func(s *server) {
		if d > 0 {
			s.shutdownTimeout = d
		}
	}
}

// Start serves until the context is canceled or the listener fails. It then
// stops accepting connections and returns after the in-flight gRPC and HTTP
// requests have finished.
//
// The wait is limited by the shutdown timeout (see WithShutdownTimeout). When it
// expires, the remaining connections are closed, which cancels their request
// contexts, a warning is logged, and Start returns without waiting for handlers
// that are still running. Hijacked HTTP connections are not waited for.
//
// HTTP requests are passed to the ServeHTTP method of the server given to
// WithHTTP.
func (s *server) Start(ctx context.Context) error {
	logger := log.FromContext(ctx)

	m := cmux.New(s.listener)

	// Register gRPC matcher first (more specific)
	if s.grpcServer != nil {
		go serveGRPC(logger, s.grpcServer, m.Match(cmux.HTTP2()))
	}

	// Register HTTP matcher second (less specific, acts as fallback)
	var httpServer *http.Server
	if s.httpServer != nil {
		httpServer = &http.Server{
			Handler:           s.httpServer,
			ReadHeaderTimeout: readHeaderTimeout,
		}
		go serveHTTP(logger, httpServer, m.Match(cmux.HTTP1Fast()))
	}

	muxErr := make(chan error, 1)
	go func() { muxErr <- m.Serve() }()

	// m.Serve is not awaited after a cancel: it does not return while a
	// connection that has sent nothing is still open.
	var err error
	select {
	case err = <-muxErr:
	case <-ctx.Done():
	}

	m.Close()
	if closeErr := s.listener.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
		logger.WithError(closeErr).Error("failed to close listener")
	}
	s.shutdown(context.WithoutCancel(ctx), logger, httpServer)

	if errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

// shutdown drains both servers at once, sharing one shutdown timeout.
func (s *server) shutdown(ctx context.Context, logger logrus.FieldLogger, httpServer *http.Server) {
	ctx, cancel := context.WithTimeout(ctx, s.shutdownTimeout)
	defer cancel()

	var wg sync.WaitGroup
	if s.grpcServer != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			stopGRPC(ctx, logger, s.grpcServer)
		}()
	}
	if httpServer != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			stopHTTP(ctx, logger, httpServer)
		}()
	}
	wg.Wait()
}

func serveGRPC(logger logrus.FieldLogger, g *grpc.Server, l net.Listener) {
	if err := g.Serve(l); err != nil && !errors.Is(err, grpc.ErrServerStopped) && !isClosed(err) {
		logger.WithError(err).Panic("gRPC server failed")
	}
}

func serveHTTP(logger logrus.FieldLogger, h *http.Server, l net.Listener) {
	if err := h.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) && !isClosed(err) {
		logger.WithError(err).Panic("HTTP server failed")
	}
}

// isClosed reports whether a serve error only says that the listener was closed.
// Stopping either server closes the listener that both of them share.
func isClosed(err error) bool {
	return errors.Is(err, cmux.ErrServerClosed) ||
		errors.Is(err, cmux.ErrListenerClosed) ||
		errors.Is(err, net.ErrClosed)
}

func stopGRPC(ctx context.Context, logger logrus.FieldLogger, g *grpc.Server) {
	select {
	case <-inBackground(g.GracefulStop):
	case <-ctx.Done():
		logger.Warn("gRPC shutdown timed out, closing connections")
		// Stop also waits for connections that are still in their handshake.
		select {
		case <-inBackground(g.Stop):
		case <-time.After(forceStopTimeout):
		}
	}
}

func stopHTTP(ctx context.Context, logger logrus.FieldLogger, h *http.Server) {
	err := h.Shutdown(ctx)
	switch {
	case err == nil, errors.Is(err, net.ErrClosed):
	case errors.Is(err, context.DeadlineExceeded):
		logger.Warn("HTTP shutdown timed out, closing connections")
		if err := h.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			logger.WithError(err).Error("failed to close HTTP server")
		}
	default:
		logger.WithError(err).Error("failed to shut down HTTP server")
	}
}

// inBackground runs f and returns a channel that is closed when f returns.
func inBackground(f func()) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	return done
}
