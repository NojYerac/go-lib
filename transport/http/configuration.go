package http

import (
	"net/http"
	"time"

	"github.com/nojyerac/go-lib/health"
	"github.com/sirupsen/logrus"
)

type Configuration struct{}

func NewConfiguration() *Configuration {
	return &Configuration{}
}

type Option func(*server)

func WithHealthChecker(h health.Checker) Option {
	return func(s *server) {
		s.h = h
	}
}

func WithMetricsHandler(mh http.Handler) Option {
	return func(s *server) {
		s.metricsHandler = mh
	}
}

// WithReadHeaderTimeout sets how long Listen and ListenAndServe wait for a
// client to send the request headers. The default is 10 seconds, which zero or a
// negative duration leaves in place. It has no effect on a server passed to
// transport.WithHTTP, which uses transport.Configuration.ReadHeaderTimeout.
func WithReadHeaderTimeout(d time.Duration) Option {
	return func(s *server) {
		if d > 0 {
			s.readHeaderTimeout = d
		}
	}
}

func WithLogger(l logrus.FieldLogger) Option {
	return func(s *server) {
		s.logger = l
	}
}

func WithMiddleware(mw func(http.Handler) http.Handler) Option {
	return func(s *server) {
		s.middleware = append(s.middleware, mw)
	}
}
