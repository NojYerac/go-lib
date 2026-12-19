# Tracing Package

The `tracing` package configures OpenTelemetry tracing providers and exposes a
convenient package-based tracer helper.

## Configuration

```go
type Configuration struct {
    ExporterType string   `config:"exporter_type" validate:"oneof=stdout file otlp_http otlp_grpc noop"`
    FilePath     string   `config:"file_path" validate:"required_if=ExporterType file"`
    OtlpEndpoint string   `config:"otlp_endpoint" validate:"required_if=ExporterType otlp_http otlp_grpc,omitempty,hostname_port"`
    SampleRatio  float64  `config:"sample_ratio" validate:"gte=0,lte=1"`
    Insecure     *bool    `config:"insecure"`
    OtlpHeaders  string   `config:"otlp_headers" validate:"omitempty,key_value_list"`
}
```

## Exporter Modes

- `stdout`: pretty-printed spans to stdout
- `file`: spans written to `FilePath`
- `otlp_http`: OTLP over HTTP, sent to `OtlpEndpoint`
- `otlp_grpc`: OTLP over gRPC, sent to `OtlpEndpoint`
- `noop`: no-op tracer provider

## Transport Security (OTLP)

Export to `otlp_http` and `otlp_grpc` is **cleartext by default**. An unset
`Insecure` (nil) and `Insecure: true` both send spans without TLS, so existing
configurations behave as before. Typical use is a local collector such as
`localhost:4318`.

To export over TLS, set `insecure` to `false`:

```go
insecure := false
cfg := &tracing.Configuration{
    ExporterType: "otlp_grpc",
    OtlpEndpoint: "collector.example.com:4317",
    SampleRatio:  1,
    Insecure:     &insecure,
}
```

Config key: `insecure` (for example `insecure: false` in a `config.*` file).

## Export Headers

`OtlpHeaders` adds headers to every OTLP export, for example an
authorization token. Use a comma-separated list of `key=value` pairs:

```text
otlp_headers: "authorization=Bearer <token>,x-tenant=acme"
```

Each key and value must be non-empty. The config loader rejects malformed
values with a validation error. If the provider is built without the loader
and the list is malformed, `NewTracerProvider` returns a no-op provider rather
than exporting unauthenticated spans or panicking.

Headers are sent in cleartext unless `insecure` is `false`. Set both when a
collector requires authentication over the network.

## Starter lifecycle

For the `otlp_http` and `otlp_grpc` exporters, the returned `Starter` owns the
whole provider. `Start` starts the exporter. `Shutdown` shuts down the
TracerProvider, which flushes buffered spans and then shuts down the exporter.
A single `Shutdown(ctx)` call is enough; there is no need to shut the provider
down separately. `Shutdown` is bounded by `ctx` and returns the context error if
the context expires first. Calling it again after it returns is safe and returns
nil.

The `stdout`, `file` and `noop` exporters have no batch processor to flush
through the Starter; their `Start` and `Shutdown` behaviour is unchanged.

## API

- `NewTracerProvider(config) (trace.TracerProvider, Starter)`
- `SetGlobal(tp trace.TracerProvider)`
- `TracerForPackage(skipMore ...int) trace.Tracer`

`NewTracerProvider` panics if the `stdout` or `file` exporter cannot be created
(for example when `FilePath` cannot be opened). This is intentional.

## Example

```go
tp, starter := tracing.NewTracerProvider(&tracing.Configuration{
    ExporterType: "otlp_http",
    OtlpEndpoint: "localhost:4318",
    SampleRatio:  0.25,
})
if err := starter.Start(ctx); err != nil {
    return err
}
defer starter.Shutdown(ctx)
tracing.SetGlobal(tp)

tracer := tracing.TracerForPackage()
ctx, span := tracer.Start(ctx, "work")
defer span.End()
```
