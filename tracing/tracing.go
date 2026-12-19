package tracing

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	stdout "go.opentelemetry.io/otel/exporters/stdout/stdouttrace"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/nojyerac/go-lib/internal/runtime"
)

type Starter interface {
	Start(context.Context) error
	Shutdown(context.Context) error
}

var _ Starter = (*noopStarter)(nil)

type noopStarter struct{}

func (*noopStarter) Start(_ context.Context) error {
	return nil
}

func (*noopStarter) Shutdown(_ context.Context) error {
	return nil
}

// exporterStarter is an unstarted OTLP span exporter. It is both the span
// exporter handed to the SDK and the lifecycle hook that starts it.
type exporterStarter interface {
	sdktrace.SpanExporter
	Start(context.Context) error
}

// providerStarter is the Starter returned for OTLP exporters. Start starts the
// exporter. Shutdown shuts down the TracerProvider, which flushes the span
// processor and then shuts down the exporter, so a single Shutdown call is
// enough to deliver buffered spans. It is bounded by the context.
type providerStarter struct {
	tp       *sdktrace.TracerProvider
	exporter exporterStarter
}

func (s *providerStarter) Start(ctx context.Context) error {
	return s.exporter.Start(ctx)
}

func (s *providerStarter) Shutdown(ctx context.Context) error {
	return s.tp.Shutdown(ctx)
}

type Configuration struct {
	ExporterType string  `config:"exporter_type" validate:"oneof=stdout file otlp_http otlp_grpc noop"`
	FilePath     string  `config:"file_path" validate:"required_if=ExporterType file"`
	OtlpEndpoint string  `config:"otlp_endpoint" validate:"required_if=ExporterType otlp_http otlp_grpc,omitempty,hostname_port"` //nolint:lll // struct tags must be on one line
	SampleRatio  float64 `config:"sample_ratio" validate:"gte=0,lte=1"`
	// Insecure selects cleartext export for the otlp_http and otlp_grpc exporters.
	// nil (unset) and true both mean cleartext, the historical default. Set it to
	// false to export over TLS.
	Insecure *bool `config:"insecure"`
	// OtlpHeaders are extra headers sent with every OTLP export, as a
	// comma-separated list of key=value pairs, for example "authorization=Bearer t,x-tenant=a".
	OtlpHeaders string `config:"otlp_headers" validate:"omitempty,key_value_list"`
}

// insecure reports whether OTLP export should be cleartext. Unset means cleartext.
func (c *Configuration) insecure() bool {
	return c.Insecure == nil || *c.Insecure
}

// NewTracerProvider builds a tracer provider and its lifecycle starter for the
// configured exporter. Unknown exporter types and OTLP header lists that fail to
// parse yield a no-op provider; callers should validate the configuration with
// the config loader first so malformed values are reported there.
//
// Panics: NewTracerProvider panics when the stdout or file exporter cannot be
// created (see stdOutTracerProviderOpts and fileTracerExporterOpts). This is
// intentional: a service whose tracing cannot be set up must stop at startup
// rather than run without the tracing it was configured for.
func NewTracerProvider(config *Configuration) (trace.TracerProvider, Starter) {
	var opts []sdktrace.TracerProviderOption
	var starter Starter = &noopStarter{}
	var exporter exporterStarter
	switch config.ExporterType {
	case "stdout":
		opts = stdOutTracerProviderOpts()
	case "file":
		opts = fileTracerExporterOpts(config)
	case "otlp_http":
		headers, err := parseHeaders(config.OtlpHeaders)
		if err != nil {
			return noop.NewTracerProvider(), starter
		}
		opts, exporter = httpTracerProviderOpts(config, headers)
	case "otlp_grpc":
		headers, err := parseHeaders(config.OtlpHeaders)
		if err != nil {
			return noop.NewTracerProvider(), starter
		}
		opts, exporter = grpcTracerProviderOpts(config, headers)
	default:
		return noop.NewTracerProvider(), starter
	}
	tp := sdktrace.NewTracerProvider(opts...)
	if exporter != nil {
		starter = &providerStarter{tp: tp, exporter: exporter}
	}
	return tp, starter
}

// parseHeaders parses a comma-separated list of key=value pairs. An empty
// string yields no headers. Each pair needs a non-empty key and value; the
// value may itself contain '='.
func parseHeaders(s string) (map[string]string, error) {
	headers := map[string]string{}
	if strings.TrimSpace(s) == "" {
		return headers, nil
	}
	for _, pair := range strings.Split(s, ",") {
		key, value, ok := strings.Cut(strings.TrimSpace(pair), "=")
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if !ok || key == "" || value == "" {
			return nil, fmt.Errorf("malformed otlp header %q: want key=value", pair)
		}
		headers[key] = value
	}
	return headers, nil
}

func SetGlobal(tp trace.TracerProvider) {
	otel.SetTracerProvider(tp)
}

func TracerForPackage(skipMore ...int) trace.Tracer {
	skip := 2
	for _, s := range skipMore {
		skip += s
	}
	return otel.Tracer(runtime.GetPackageName(skip))
}

// stdOutTracerProviderOpts panics if the stdout exporter cannot be created.
// The panic is intentional; see NewTracerProvider.
func stdOutTracerProviderOpts() []sdktrace.TracerProviderOption {
	exporter, err := stdout.New(stdout.WithPrettyPrint())
	if err != nil {
		panic(err)
	}
	return []sdktrace.TracerProviderOption{
		sdktrace.WithSyncer(exporter),
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
	}
}

func httpTracerProviderOpts(
	config *Configuration, headers map[string]string,
) ([]sdktrace.TracerProviderOption, exporterStarter) {
	opts := []otlptracehttp.Option{
		otlptracehttp.WithEndpoint(config.OtlpEndpoint),
		otlptracehttp.WithHeaders(headers),
	}
	if config.insecure() {
		opts = append(opts, otlptracehttp.WithInsecure())
	}
	exporter := otlptracehttp.NewUnstarted(opts...)
	return []sdktrace.TracerProviderOption{
		sdktrace.WithSampler(sdktrace.ParentBased(
			sdktrace.TraceIDRatioBased(config.SampleRatio),
		)),
		sdktrace.WithSyncer(exporter),
	}, exporter
}

func grpcTracerProviderOpts(
	config *Configuration, headers map[string]string,
) ([]sdktrace.TracerProviderOption, exporterStarter) {
	opts := []otlptracegrpc.Option{
		otlptracegrpc.WithEndpoint(config.OtlpEndpoint),
		otlptracegrpc.WithHeaders(headers),
	}
	if config.insecure() {
		opts = append(opts, otlptracegrpc.WithInsecure())
	}
	exporter := otlptracegrpc.NewUnstarted(opts...)
	return []sdktrace.TracerProviderOption{
		sdktrace.WithSampler(sdktrace.ParentBased(
			sdktrace.TraceIDRatioBased(config.SampleRatio),
		)),
		sdktrace.WithBatcher(exporter),
	}, exporter
}

// fileExporter wraps a stdout exporter writing to a file so that shutting the
// exporter down also closes the file it owns.
type fileExporter struct {
	sdktrace.SpanExporter
	closer io.Closer
}

func (e *fileExporter) Shutdown(ctx context.Context) error {
	err := e.SpanExporter.Shutdown(ctx)
	if cerr := e.closer.Close(); cerr != nil && err == nil {
		err = fmt.Errorf("closing trace file: %w", cerr)
	}
	return err
}

// fileTracerExporterOpts panics if the trace file cannot be opened or the
// exporter cannot be created. The panic is intentional; see NewTracerProvider.
func fileTracerExporterOpts(config *Configuration) []sdktrace.TracerProviderOption {
	writer, err := os.OpenFile(config.FilePath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		panic(err)
	}
	stdExporter, err := stdout.New(stdout.WithWriter(writer))
	if err != nil {
		_ = writer.Close()
		panic(err)
	}
	exporter := &fileExporter{SpanExporter: stdExporter, closer: writer}
	return []sdktrace.TracerProviderOption{
		sdktrace.WithSyncer(exporter),
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
	}
}
