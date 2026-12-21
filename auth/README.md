# Auth Package

The `auth` package provides reusable authentication primitives for services using
`go-lib`.

## Configuration

```go
type Configuration struct {
    Issuer           string        `config:"auth_issuer" validate:"required"`
    Audience         string        `config:"auth_audience" validate:"required"`
    HMACSecret       string        `config:"auth_hmac_secret" validate:"required_without=JWKSURL"`
    JWKSURL          string        `config:"auth_jwks_url" validate:"omitempty,url"`
    MaxTokenLifetime time.Duration `config:"auth_max_token_lifetime" validate:"min=0s"`
    ClockSkew        time.Duration `config:"auth_clock_skew" validate:"min=0s"`
}
```

The mode is chosen by config:

- **HMAC mode (default):** `JWKSURL` is empty and `HMACSecret` is required.
  `NewConfiguration()` defaults `ClockSkew` to `30s`. Behaviour is unchanged.
- **Asymmetric mode:** `JWKSURL` is set. `HMACSecret` is ignored.
  `NewJWKSConfiguration()` defaults `ClockSkew` to `60s`.
  `MaxTokenLifetime` bounds `exp - iat`; `0` disables the check.

## Asymmetric mode (JWKS)

`NewValidator` fetches the key set from `JWKSURL` and caches it:

- The cache lifetime comes from `Cache-Control: max-age`; default `5m` when absent.
- An unknown `kid` triggers a refresh, rate-limited to once per 30s.
  If the key set has expired and the refresh is rate-limited, the token is refused.
- Keys are selected by `kid`. Each key implies its algorithm (EC P-256 → `ES256`,
  OKP Ed25519 → `EdDSA`, RSA ≥ 2048 bits → `RS256`). If the JWK carries `alg`,
  it must match the key type. The token `alg` must match the key's algorithm.
- Accepted algorithms: `ES256`, `EdDSA`, `RS256`. Refused: `none`, all HMAC
  algorithms, and any token with a `jku`, `x5u` or `x5c` header.
- Required claims: `sub`, `iss`, `aud`, `exp`, `iat`. The configured audience
  must be a member of `aud`. Clock skew applies to `exp`, `nbf` and `iat`.

### Signing (walking skeleton helper)

```go
signer, err := auth.NewSignerFromPEMFile("key-2026-12", "/etc/svc/es256.pem") // PKCS#8 or SEC1, P-256
// or: signer, err := auth.NewSigner("key-2026-12", cryptoSigner) // any P-256 crypto.Signer

token, err := signer.Sign(jwt.MapClaims{...}) // ES256, kid in header
jwksDoc, err := signer.JWKS()                 // serve this at the JWKS URL
```

There is no KMS integration and no key rotation tooling; the caller owns key
material.

## API

- `NewValidator(config, opts...) Validator`
- `NewJWKSConfiguration() *Configuration`
- `NewSigner(kid, crypto.Signer) (*Signer, error)`
- `NewSignerFromPEMFile(kid, path) (*Signer, error)`
- `(*Signer).Sign(jwt.Claims) (string, error)`
- `(*Signer).JWKS() ([]byte, error)`
- `WithNow(func() time.Time) Option` (useful for deterministic tests)
- `WithClaims(ctx, claims) context.Context`
- `FromContext(ctx) (*Claims, bool)`
- `(*Claims).HasRole(role)`
- `(*Claims).HasAnyRole(roles...)`
- `HTTPStatus(err) int`
- `GRPCCode(err) codes.Code`

## Error Mapping

The package exposes common auth errors and transport-neutral mapping helpers.

- `ErrMissingToken`, `ErrInvalidToken`, `ErrTokenExpired`
  - HTTP: `401 Unauthorized`
  - gRPC: `Unauthenticated`
- `ErrPermissionDenied`
  - HTTP: `403 Forbidden`
  - gRPC: `PermissionDenied`

## Example

```go
cfg := auth.NewConfiguration()
cfg.Issuer = "issuer.test"
cfg.Audience = "orders-service"
cfg.HMACSecret = os.Getenv("AUTH_HMAC_SECRET")

validator := auth.NewValidator(cfg)
claims, err := validator.Validate(ctx, bearerToken)
if err != nil {
    status := auth.HTTPStatus(err)
    _ = status
    return
}

ctx = auth.WithClaims(ctx, claims)
if claims.HasAnyRole("admin", "writer") {
    // allow write operation
}
```
