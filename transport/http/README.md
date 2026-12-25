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
- `WithReadHeaderTimeout(time.Duration)`: how long `Listen` and
  `ListenAndServe` wait for request headers. The default is 10s; zero or a
  negative value keeps it. Under `transport.Server`, set
  `transport.Configuration.ReadHeaderTimeout` instead.

`WithAuthMiddleware` applies to every route added with `Handle` or
`HandleFunc`, and is default-deny:

| Route's policy       | No or invalid token | Valid token                    |
| -------------------- | ------------------- | ------------------------------ |
| `authz.Public()`     | runs, no claims     | runs, no claims (token unread) |
| role requirement     | `401`               | runs if satisfied, else `403`  |
| none                 | `401`               | `403`                          |

**Behaviour change:** a route with no policy used to run without
authentication. Pass every route to `policies.VerifyCoverage` at startup.

A route takes only its own policy. The key's method must be the request's, and
its path must be one of:

- the pattern registered on this server, with the `/api` prefix. Literals must
  equal literals and each wildcard must be the same kind: `{id}` (also `:id` or
  `*`, names are ignored), `{path...}` or `{$}`.
- the request's exact path, such as `/api/flags/me` on `/api/flags/{id}`. This
  wins over the pattern.

So:

- A `Public()` entry for `/api/users/{id}` does not open a `/api/users/export`
  route. That route needs its own entry.
- A trailing slash matters. A subtree route `/api/docs/` needs the key
  `"GET /api/docs/"`, which covers the whole subtree. `authz.HTTPOperation`
  drops the slash, so write that key as a string.
- `HEAD` needs its own policy, although `ServeMux` serves it from a `GET`
  pattern.

The policy keys are read once, when the server serves its first request. Fill the
map before then; a key added later is not seen.

`VerifyCoverage` follows the same pattern rule, so pass it each route as
`"METHOD /path"`, with the path exactly as registered (with `/api`, and with any
trailing slash). It only checks what you pass:

- A route needs an entry written as its pattern. Exact-path entries for some
  requests on a wildcard route do not cover the route.
- A `GET` route also serves `HEAD`. Pass `"HEAD /path"` too if you need it.
- Always give the method. A string without one is looked up as a gRPC method
  name, which this middleware never matches.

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
