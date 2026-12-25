# go-lib

[![Go Reference](https://pkg.go.dev/badge/github.com/nojyerac/go-lib.svg)](https://pkg.go.dev/github.com/nojyerac/go-lib)
[![Go Report Card](https://goreportcard.com/badge/github.com/nojyerac/go-lib)](https://goreportcard.com/report/github.com/nojyerac/go-lib)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](https://opensource.org/licenses/MIT)

> **Personal toolkit for Go microservices**  
> Opinionated, reusable building blocks extracted from real projects.

## Behaviour change: auth middleware is default-deny

`transporthttp.WithAuthMiddleware`, `transportgrpc.AuthServerOptions` and the
two gRPC auth interceptors now refuse a route or method that has no policy.
Before this change they ran its handler with no authentication.

If your policy map is incomplete, requests that used to succeed now get
`401`/`403` (HTTP) or `Unauthenticated`/`PermissionDenied` (gRPC). Before you
upgrade:

- Give every route a policy, or mark it `authz.Public()` to allow callers
  without a token. `Public()` routes no longer read the token at all, so their
  handlers get no claims.
- HTTP `HEAD` requests need their own `HEAD` policy, even where a `GET` pattern
  serves them.
- Write each HTTP policy as the route's own pattern or an exact path. An entry
  that only resembles the route is ignored, and a trailing slash matters. See
  the [HTTP rules](./transport/http/README.md).
- Check the map at startup, passing every route you expose. For HTTP, pass each
  one as `"METHOD /path"`, with the path written as its registered pattern:

  ```go
  if err := policies.VerifyCoverage(routes...); err != nil {
      log.Fatal(err)
  }
  ```

`/livez`, `/version`, `/healthz`, `/metrics` and the standard gRPC health and
reflection methods stay reachable without a policy. See the
[HTTP](./transport/http/README.md) and [gRPC](./transport/grpc/README.md)
details.

## Why This Exists

This is a **personal library** built to capture patterns I've used across multiple Go microservices. Instead of copying boilerplate between projects, I've extracted common components into a shared toolkit.

**What it provides:**

- Configuration loading with validation (env vars, files, defaults)
- Structured logging (logrus-based with context support)
- Health checks and liveness probes
- Metrics (Prometheus-compatible) and distributed tracing (OTLP)
- HTTP and gRPC server scaffolding
- JWT authentication and role-based authorization
- Database connection management (PostgreSQL-focused)
- Audit logging for mutation tracking

**Not a public library.** This is a learning project and personal toolbox. APIs may change without notice. If you find it useful, feel free to fork or take inspiration—but expect rough edges.

## Quick Start

The fastest way to start a new service is with the **scaffold** generator.
It creates a fully wired, compilable skeleton in one command:

```bash
go run github.com/nojyerac/go-lib/scaffold \
  --name orders \
  --module github.com/acme/orders

cd orders
go mod tidy
make run   # no TLS, port 8080, stdout tracing
```

The generated service ships with:

- Signal-aware entry-point with clean shutdown
- Config loading from env vars (prefixed `ORDERS_`)
- Structured JSON logging, Prometheus metrics, and OpenTelemetry tracing
- `/livez`, `/healthz`, `/metrics`, and `/version` endpoints
- Multi-stage Dockerfile, Makefile, and a GitHub Actions CI workflow

See the **[scaffold README](./scaffold/README.md)** for the full flag reference,
generated layout, and how to add routes or gRPC services.

## Available Packages

Each package is documented in its own README with usage examples.

### Scaffold

**[scaffold](./scaffold/README.md)** - One-command generator that creates a production-ready service skeleton wired to go-lib.

```bash
go run github.com/nojyerac/go-lib/scaffold --name orders --module github.com/acme/orders
```

### Configuration

**[config](./config/README.md)** - Load and validate configuration from environment variables, files, and defaults.

```go
import "github.com/nojyerac/go-lib/config"

cfg := &MyConfig{}
loader := config.NewConfigLoader("myapp")
loader.RegisterConfig(cfg)
loader.InitAndValidate()
```

### Logging

**[log](./log/README.md)** - Structured logging with context support (logrus-based).

```go
import (
  "context"

  "github.com/nojyerac/go-lib/log"
)

logger := log.NewLogger(log.NewConfiguration())
logger.Info("service started")

ctx := log.WithLogger(context.Background(), logger.WithField("user_id", "123"))
log.FromContext(ctx).Info("user action")
```

### Health Checks

**[health](./health/README.md)** - Readiness and liveness probes for Kubernetes deployments.

```go
import "github.com/nojyerac/go-lib/health"

checker := health.NewChecker(health.NewConfiguration())
checker.Register("database", dbHealthCheck) // func(context.Context) error
go checker.Start(context.Background())

// Pass checker to transporthttp.WithHealthChecker to serve /healthz
```

### Metrics

**[metrics](./metrics/README.md)** - Prometheus-compatible metrics collection.

```go
import "github.com/nojyerac/go-lib/metrics"

provider, handler, err := metrics.NewMetricProvider()
if err != nil {
  return err
}
metrics.SetGlobal(provider)

// provider is an OpenTelemetry MeterProvider; create instruments from a Meter
counter, err := metrics.MeterForPackage().Int64Counter("jobs_processed")
if err != nil {
  return err
}
counter.Add(ctx, 1)

// Pass handler to transporthttp.WithMetricsHandler to serve /metrics
```

### Tracing

**[tracing](./tracing/README.md)** - Distributed tracing with OpenTelemetry (OTLP exporter).

```go
import "github.com/nojyerac/go-lib/tracing"

tp, starter := tracing.NewTracerProvider(&tracing.Configuration{
  ExporterType: "otlp_http",
  OtlpEndpoint: "localhost:4318",
  SampleRatio:  1,
})
tracing.SetGlobal(tp)

// Start blocks until ctx is canceled. Canceling ctx flushes buffered spans.
ctx, stop := context.WithCancel(context.Background())
done := make(chan struct{})
go func() {
  defer close(done)
  if err := starter.Start(ctx); err != nil && !errors.Is(err, context.Canceled) {
    log.Printf("tracing: %v", err)
  }
}()

// ... run the service ...

stop()
<-done // wait for the flush to finish
```

OTLP export is cleartext by default. To use TLS or send auth headers, see
[tracing/README.md](./tracing/README.md) for `insecure` and `otlp_headers`.

### HTTP Transport

**[transport/http](./transport/http/README.md)** - HTTP server with middleware, auth, and observability built-in.

```go
import transporthttp "github.com/nojyerac/go-lib/transport/http"

server := transporthttp.NewServer(
  transporthttp.NewConfiguration(),
  transporthttp.WithLogger(logger),
  transporthttp.WithHealthChecker(checker),
)
server.HandleFunc("GET /users", handleUsers) // served at GET /api/users
```

### gRPC Transport

**[transport/grpc](./transport/grpc/README.md)** - gRPC server with interceptors for auth, logging, and metrics.

```go
import (
  transportgrpc "github.com/nojyerac/go-lib/transport/grpc"
  "google.golang.org/grpc"
)

transportgrpc.SetLogger(logger) // before the first NewServer or ClientConn call
server := transportgrpc.NewServer(func(s *grpc.Server) {
  // Register your gRPC services on s
})
```

### Authentication

**[auth](./auth/README.md)** - JWT validation with HMAC and RSA support.

```go
import "github.com/nojyerac/go-lib/auth"

cfg := auth.NewConfiguration()
cfg.Issuer = "myapp"
cfg.Audience = "api"
cfg.HMACSecret = os.Getenv("AUTH_HMAC_SECRET")

validator := auth.NewValidator(cfg)
claims, err := validator.Validate(ctx, tokenString)
if err != nil {
  return err // auth.HTTPStatus(err) and auth.GRPCCode(err) map it
}
ctx = auth.WithClaims(ctx, claims)
```

### Authorization

**[authz](./authz/README.md)** - Role-based access control with policy enforcement.

```go
import (
  "github.com/nojyerac/go-lib/auth"
  "github.com/nojyerac/go-lib/authz"
)

policies := authz.NewPolicyMap()
policies.Set(authz.HTTPOperation("GET", "/api/admin"), authz.RequireAny("admin"))

claims, _ := auth.FromContext(ctx) // nil claims fail a role requirement
if err := policies.Authorize(claims, authz.HTTPOperation("GET", "/api/admin")); err != nil {
  return err // auth.ErrPermissionDenied, also for operations with no policy
}
```

### Database

**[db](./db/README.md)** - PostgreSQL connection management with health checks.

```go
import "github.com/nojyerac/go-lib/db"

// Register a driver in your main package: import _ "github.com/lib/pq"
cfg := db.NewConfiguration()
cfg.DBConnStr = os.Getenv("DATABASE_URL")

conn := db.NewDatabase(cfg)
if err := conn.Open(ctx); err != nil {
  return err
}
defer conn.Close()
```

### Audit Logging

**[audit](./audit/README.md)** - Audit events for mutations, written to stdout or sent over HTTP.

```go
import "github.com/nojyerac/go-lib/audit"

cfg := audit.NewConfiguration()
cfg.AuditLoggerType = "stdout" // the default, "noop", discards events

logger, err := audit.NewAuditLogger(cfg)
if err != nil {
  return err
}

// actorID must be a version 4 UUID; before and after are map[string]any
if err := logger.LogChange(ctx, actorID, "user.update", before, after); err != nil {
  return err
}
```

### Versioning

**[version](./version/README.md)** - Build metadata injection for version tracking.

```go
import "github.com/nojyerac/go-lib/version"

version.SetServiceName("myapp")
version.SetSemVer("1.2.3")
info := version.GetVersion()
```

## Roadmap

See [ROADMAP.md](./ROADMAP.md) for planned features and improvements.

## Developer Guide

### Requirements

- Go `1.25+`
- Tooling: `ginkgo`, `golangci-lint`, `mockery`

### Common Commands

From `go-lib/`:

```bash
go test ./...             # Run all tests
ginkgo -r                 # Run tests with Ginkgo runner
golangci-lint run         # Lint codebase
./scripts/generate.sh     # Generate mocks and codegen
```

### Adding a New Package

1. Keep package APIs small and interface-first (similar to existing packages).
2. Add/update tests for behavior and integration points.
3. Document defaults, options, and usage in a package README.
4. Add the package link in this README when it is ready for use.

## License

MIT License - This is personal code, use at your own risk.
