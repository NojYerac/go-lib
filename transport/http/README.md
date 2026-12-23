# Transport HTTP Package

The `transport/http` package wraps `net/http` with:

- utility endpoints (`/livez`, `/version`, optional `/healthz`, `/metrics`)
- API route registration with method patterns
- telemetry + structured request logging middleware
- panic recovery middleware

## API

### `NewServer(config *Configuration, opts ...Option) Server`

Returns a server implementing:

- `Handle(pattern string, handler http.Handler)`
- `HandleFunc(pattern string, fn func(http.ResponseWriter, *http.Request))`
- `ServeHTTP`, `Listen`, `ListenAndServe`

### Options

- `WithHealthChecker(health.Checker)`
- `WithMetricsHandler(http.Handler)`
- `WithLogger(logrus.FieldLogger)`
- `WithMiddleware(func(http.Handler) http.Handler)`
- `WithAuthMiddleware(auth.Validator, authz.PolicyMap)`

`WithAuthMiddleware` applies to every route added with `Handle` or
`HandleFunc`, and is default-deny:

| Route's policy       | No or invalid token | Valid token                    |
| -------------------- | ------------------- | ------------------------------ |
| `authz.Public()`     | runs, no claims     | runs, no claims (token unread) |
| role requirement     | `401`               | runs if satisfied, else `403`  |
| none                 | `401`               | `403`                          |

**Behaviour change:** a route with no policy used to run without
authentication. Pass every route to `policies.VerifyCoverage` at startup.

Policies are looked up by the request's method and path:

- `HEAD` needs its own policy, although `ServeMux` serves it from a `GET`
  pattern. `VerifyCoverage` only checks the operations you pass it.
- An encoded `/`, `?`, `#` or outer space in a path segment is not decoded for
  the lookup, so it cannot select another route's policy.

The utility endpoints below do not pass through the middleware and need no
policy.

## Routes

Always available:

- `GET /livez` → `200 ok`
- `GET /version` → JSON `version.GetVersion()`

Optional:

- `GET /healthz` if `WithHealthChecker` is set
  - returns `200` when healthy, `503` when unhealthy
  - `?v` adds verbose report body
- `GET /metrics` if `WithMetricsHandler` is set

Custom API routes are mounted under `/api`.

Example: `Handle("GET /orders", h)` serves `GET /api/orders`.

## Example

```go
h := transporthttp.NewServer(
    transporthttp.NewConfiguration(),
    transporthttp.WithLogger(logger),
    transporthttp.WithHealthChecker(checker),
    transporthttp.WithMetricsHandler(metricsHandler),
)

h.HandleFunc("GET /orders", func(w http.ResponseWriter, r *http.Request) {
    w.WriteHeader(http.StatusOK)
    _, _ = w.Write([]byte("[]"))
})
```

## Auth Example

```go
policies := authz.NewPolicyMap()
policies.Set(authz.HTTPOperation("GET", "/api/orders"), authz.RequireAny("reader", "admin"))

h := transporthttp.NewServer(
    transporthttp.NewConfiguration(),
    transporthttp.WithAuthMiddleware(validator, policies),
)
```
