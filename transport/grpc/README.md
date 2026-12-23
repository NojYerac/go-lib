# Transport gRPC Package

The `transport/grpc` package provides opinionated gRPC client/server setup with
telemetry, logging, metrics, and panic recovery interceptors.

## API

### Client

- `ClientConn(target string, opts ...ClientOpt) (*grpc.ClientConn, error)`
- `WithDialOptions(...grpc.DialOption)`
- `WithHealthChecker(health.Checker)`

When no dial options are provided, insecure transport credentials are used.

If a health checker is provided, a `grpc_client` check is registered and passes
when connection state is `Ready` or `Idle`.

### Server

- `NewServer(registerServices func(*grpc.Server), opts ...grpc.ServerOption) *grpc.Server`
- `SetLogger(logrus.FieldLogger)`
- `AuthServerOptions(auth.Validator, authz.PolicyMap) []grpc.ServerOption`
- `AuthUnaryServerInterceptor(auth.Validator, authz.PolicyMap) grpc.UnaryServerInterceptor`
- `AuthStreamServerInterceptor(auth.Validator, authz.PolicyMap) grpc.StreamServerInterceptor`

`NewServer` applies:

- OpenTelemetry gRPC handlers
- Prometheus interceptors
- logging interceptors
- panic recovery interceptors

A panic in a handler, or in an interceptor added with
`grpc.ChainUnaryInterceptor` or `grpc.ChainStreamInterceptor` (including
`AuthServerOptions`), is returned as `codes.Internal` with the message
`internal error`. The panic value and stack are not sent to the client; they are
logged once, at error level, with the server logger. Set it with `SetLogger` or
`log.SetDefaultCtxLogger` before the first `NewServer` or `ClientConn`:
without one the server logger discards its output, and the panic leaves no
record.
grpc runs `grpc.UnaryInterceptor` and `grpc.StreamInterceptor` ahead of every
chained interceptor, so a panic in one of those is not recovered and stops the
process. Add interceptors with the chain options.

`AuthServerOptions` provides auth interceptors for unary and stream RPCs.
Only RPCs present in the policy map are enforced. Missing/invalid tokens map to
`Unauthenticated`; failed role checks map to `PermissionDenied`.

## Example

```go
grpcSrv := transportgrpc.NewServer(func(s *grpc.Server) {
    pb.RegisterMyServiceServer(s, impl)
}, transportgrpc.AuthServerOptions(validator, policies)...)

conn, err := transportgrpc.ClientConn(
    "localhost:8080",
    transportgrpc.WithDialOptions(grpc.WithTransportCredentials(insecure.NewCredentials())),
)
if err != nil {
    panic(err)
}
defer conn.Close()
```
