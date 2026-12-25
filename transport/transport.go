package transport

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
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

// Defaults for the Configuration timeouts. The server reads the timeouts from its
// Configuration; these only fill in the fields that are left at zero.
const (
	defaultShutdownTimeout   = 15 * time.Second
	defaultForceStopTimeout  = time.Second
	defaultReadHeaderTimeout = 10 * time.Second
)

// Configuration configures a Server.
//
// A timeout of zero means its default and a negative timeout is invalid. In
// config files and environment variables, give timeouts with a unit, such as
// "30s": a bare number is read as nanoseconds.
type Configuration struct {
	NoTLS    bool   `config:"no_tls"`
	PubCert  string `config:"tls_public_cert" validate:"required_unless=NoTLS true"`
	PrivKey  string `config:"tls_private_key" validate:"required_unless=NoTLS true"`
	RootCA   string `config:"tls_root_ca"`
	Hostname string `config:"hostname" validate:"required,hostname_rfc1123"`
	Port     string `config:"port" validate:"required,numeric,min=1,max=65535"`
	// ShutdownTimeout is how long Start waits for in-flight requests before it
	// closes their connections. The default is 15 seconds.
	ShutdownTimeout time.Duration `config:"shutdown_timeout" validate:"min=0s"`
	// ForceStopTimeout is how much longer Start waits for the gRPC server to stop
	// after ShutdownTimeout has expired. The default is 1 second.
	ForceStopTimeout time.Duration `config:"force_stop_timeout" validate:"min=0s"`
	// ReadHeaderTimeout is how long the HTTP server waits for a client to send
	// the request headers. It also limits how long a new connection may take to
	// show whether it speaks HTTP or gRPC, the TLS handshake included. The
	// default is 10 seconds.
	ReadHeaderTimeout time.Duration `config:"read_header_timeout" validate:"min=0s"`
}

func NewConfiguration() *Configuration {
	return &Configuration{
		Hostname:          "0.0.0.0",
		Port:              "80",
		ShutdownTimeout:   defaultShutdownTimeout,
		ForceStopTimeout:  defaultForceStopTimeout,
		ReadHeaderTimeout: defaultReadHeaderTimeout,
	}
}

// withDefaultTimeouts returns a copy of c in which every timeout that is zero has
// its default, so that a Configuration built by hand works like one from
// NewConfiguration.
func (c *Configuration) withDefaultTimeouts() (Configuration, error) {
	resolved := *c
	for _, t := range []struct {
		name     string
		value    *time.Duration
		fallback time.Duration
	}{
		{"shutdown_timeout", &resolved.ShutdownTimeout, defaultShutdownTimeout},
		{"force_stop_timeout", &resolved.ForceStopTimeout, defaultForceStopTimeout},
		{"read_header_timeout", &resolved.ReadHeaderTimeout, defaultReadHeaderTimeout},
	} {
		if *t.value < 0 {
			return resolved, fmt.Errorf("%s must not be negative: %s", t.name, *t.value)
		}
		if *t.value == 0 {
			*t.value = t.fallback
		}
	}
	return resolved, nil
}

type Server interface {
	Start(context.Context) error
}

type server struct {
	config     Configuration
	grpcServer *grpc.Server
	httpServer libhttp.Server
	listener   net.Listener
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

// NewServer returns a Server that listens as config says, or on the listener
// given to WithListener. It copies config, so later changes to it have no effect.
func NewServer(config *Configuration, opts ...Option) (Server, error) {
	resolved, err := config.withDefaultTimeouts()
	if err != nil {
		return nil, err
	}
	s := &server{
		config: resolved,
	}
	for _, applyOpt := range opts {
		applyOpt(s)
	}
	if s.listener == nil {
		target := net.JoinHostPort(config.Hostname, config.Port)
		if s.listener, err = getListener(target, config); err != nil {
			return nil, err
		}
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

// WithListener makes the server accept connections from l instead of listening
// on the configured address. l is used as it is: the TLS settings of the
// Configuration are not applied to it.
func WithListener(l net.Listener) Option {
	return func(s *server) {
		s.listener = l
	}
}

// Start serves until the context is canceled or the listener fails. It then
// stops accepting connections and returns after the in-flight gRPC and HTTP
// requests have finished.
//
// The wait is limited by Configuration.ShutdownTimeout. When it
// expires, the remaining connections are closed, which cancels their request
// contexts, a warning is logged, and Start returns without waiting for handlers
// that are still running. Hijacked HTTP connections are not waited for.
//
// HTTP requests are passed to the ServeHTTP method of the server given to
// WithHTTP.
func (s *server) Start(ctx context.Context) error {
	logger := log.FromContext(ctx)

	m := cmux.New(s.listener)
	// A connection that does not send enough to be matched is closed. Without a
	// limit it would stay open, and keep m.Serve from returning.
	m.SetReadTimeout(s.config.ReadHeaderTimeout)

	// Register gRPC matcher first (more specific)
	if s.grpcServer != nil {
		go serveGRPC(logger, s.grpcServer, m.Match(cmux.HTTP2()))
	}

	// Register HTTP matcher second (less specific, acts as fallback)
	var httpServer *http.Server
	if s.httpServer != nil {
		httpServer = &http.Server{
			Handler:           s.httpServer,
			ReadHeaderTimeout: s.config.ReadHeaderTimeout,
		}
		go serveHTTP(logger, httpServer, m.Match(cmux.HTTP1Fast()))
	}

	muxErr := make(chan error, 1)
	go func() { muxErr <- m.Serve() }()

	// m.Serve is not awaited after a cancel: it does not return until every
	// unmatched connection has been closed, which can take ReadHeaderTimeout.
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
	ctx, cancel := context.WithTimeout(ctx, s.config.ShutdownTimeout)
	defer cancel()

	var wg sync.WaitGroup
	if s.grpcServer != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			stopGRPC(ctx, logger, s.grpcServer, s.config.ForceStopTimeout)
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

func stopGRPC(ctx context.Context, logger logrus.FieldLogger, g *grpc.Server, forceStopTimeout time.Duration) {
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
