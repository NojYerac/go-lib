# Authz Package

The `authz` package provides reusable role-based authorization primitives that
work with `auth.Claims` from the `auth` package.

## API

### Requirement constructors

- `RequireAny(roles ...string) Requirement`
- `RequireAll(roles ...string) Requirement`

Both constructors remove empty and duplicate role values.

### `type Requirement struct`

- `AnyOf []string`: user must have at least one role from this list.
- `AllOf []string`: user must have every role from this list.
- `IsEmpty() bool`
- `SatisfiedBy(claims *auth.Claims) bool`

If both `AnyOf` and `AllOf` are populated, both conditions must pass.

### Authorization helper

- `Authorize(claims *auth.Claims, requirement Requirement) error`

Returns `auth.ErrPermissionDenied` when the requirement is not satisfied.

### Public marker

- `Public() Requirement`: marks a route that is reachable without a token.
- `(Requirement).IsPublic() bool`

`Public()` is the only way to allow anonymous access. A zero `Requirement{}`
is still treated as satisfied by any caller (see Default-deny below).

### Policy mapping helpers

- `type PolicyMap map[string]Requirement`
- `NewPolicyMap() PolicyMap`
- `(PolicyMap).Set(operation string, requirement Requirement)`
- `(PolicyMap).Requirement(operation string) (Requirement, bool)`
- `(PolicyMap).Authorize(claims *auth.Claims, operation string) error`
- `(PolicyMap).Uncovered(routes ...string) []string`
- `(PolicyMap).VerifyCoverage(routes ...string) error`
- `HTTPOperation(method, path string) string`
- `GRPCOperation(fullMethod string) string`

### Default-deny

**Behaviour change for consumers:** an operation with no matching policy and no
`Public()` marker is denied. `PolicyMap.Authorize` returns
`auth.ErrPermissionDenied` for such operations. Previously, callers that wrote
`if req, ok := Requirement(op); ok { Authorize(...) }` ran unmatched routes
without any check (fail-open). Use `PolicyMap.Authorize` so unmatched routes
are denied by default. The auth middleware in `transport/http` and
`transport/grpc` is default-deny too; their READMEs list what is exempt. The
HTTP middleware is stricter than `Requirement`: it applies an entry only to the
route it was written for.

**Behaviour change for consumers:** `Uncovered` and `VerifyCoverage` now follow
the HTTP middleware's rule instead of `Requirement`'s, so a startup check that
passed before can now fail. It fails for a route with no entry of its own, such
as `/v1/flags/export` beside `/v1/flags/{id}`, a subtree whose key lost its
trailing slash, or a request path such as `/v1/flags/123` passed in place of its
pattern. `:id` and `*` are wildcards in a key, but literal text in a route, as
they are to `ServeMux`.

At startup, pass every route the service exposes to `VerifyCoverage`. It returns
an error naming each route that has neither a policy nor `Public()`:

```go
if err := policies.VerifyCoverage(routes...); err != nil {
    log.Fatal(err)
}
```

Pass HTTP routes as `"METHOD /path"`, with the path written as its `ServeMux`
pattern, and gRPC methods as `/flag.v1.FlagService/GetFlag`. `HTTPOperation`
drops a trailing slash, so write a subtree route such as `"GET /v1/docs/"` as a
string.

For HTTP policies, path-parameter templates are supported in keys, including
`{id}` and `:id` segment formats (for example, `GET /v1/flags/{id}`).

## Example

```go
claims := &auth.Claims{Subject: "user-1", Roles: []string{"reader"}}

policies := authz.NewPolicyMap()
policies.Set(authz.HTTPOperation("GET", "/v1/flags"), authz.RequireAny("reader", "admin"))

policies.Set(authz.HTTPOperation("GET", "/v1/health"), authz.Public())

if err := policies.Authorize(claims, authz.HTTPOperation("GET", "/v1/flags")); err != nil {
    // map with auth.HTTPStatus(err) or auth.GRPCCode(err)
}
```
