package tracing

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	stdout "go.opentelemetry.io/otel/exporters/stdout/stdouttrace"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/nojyerac/go-lib/internal/runtime"
)

// flushTimeout bounds the flush and shutdown of the TracerProvider when a
// Starter stops. The context that stopped Start is already canceled by then, so
// the flush runs on its own deadline.
const flushTimeout = 5 * time.Second

// errAlreadyStarted is returned by a second Start call on the same Starter. A
// Starter runs its lifecycle once; a second call is rejected rather than
// starting a second exporter or flushing twice.
var errAlreadyStarted = errors.New("tracing starter already started")

// Starter runs the lifecycle of a tracer provider. Start blocks until ctx is
// done, then flushes spans and releases resources before returning nil, or
// returns the flush error. Run it in a goroutine and cancel ctx to stop it.
// Start may be called at most once; later calls return an error. There is no
// separate Shutdown: canceling the context is the only way to stop.
type Starter interface {
	Start(context.Context) error
}

// blockingStarter is the Starter for the noop provider. It has no resources to
// manage, so Start only waits for ctx to be done.
type blockingStarter struct {
	started atomic.Bool
}

var _ Starter = (*blockingStarter)(nil)

func (s *blockingStarter) Start(ctx context.Context) error {
	if !s.started.CompareAndSwap(false, true) {
		return errAlreadyStarted
	}
	<-ctx.Done()
	return nil
}

// otlpExporter is the exporter behavior the OTLP starter needs.
type otlpExporter interface {
	sdktrace.SpanExporter
	Start(context.Context) error
}

var errExporterNotStarted = errors.New("otlp exporter not started: span dropped before Start")

// gatedExporter exports spans only after its Start has succeeded. A span can
// end before the goroutine running Start has started the exporter; exporting
// then would race with the exporter's setup, so such spans are dropped with an
// error instead. The started flag is set after Start returns, so a reader that
// sees it also sees the exporter's setup.
type gatedExporter struct {
	inner   otlpExporter
	started atomic.Bool
}

func (g *gatedExporter) Start(ctx context.Context) error {
	if err := g.inner.Start(ctx); err != nil {
		return err
	}
	g.started.Store(true)
	return nil
}

func (g *gatedExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	if !g.started.Load() {
		return errExporterNotStarted
	}
	return g.inner.ExportSpans(ctx, spans)
}

func (g *gatedExporter) Shutdown(ctx context.Context) error {
	return g.inner.Shutdown(ctx)
}

// providerStarter owns the TracerProvider lifecycle. Start starts the exporter
// when there is one, blocks until ctx is done, then flushes and shuts down the
// provider. The stdout and file exporters are synchronous and need no start;
// shutting the provider down closes the file they own.
type providerStarter struct {
	tp       *sdktrace.TracerProvider
	exporter otlpExporter // nil when the exporter needs no explicit start
	started  atomic.Bool
}

var _ Starter = (*providerStarter)(nil)

func newProviderStarter(tp *sdktrace.TracerProvider, exporter otlpExporter) *providerStarter {
	return &providerStarter{tp: tp, exporter: exporter}
}

// Start blocks until ctx is done. It returns the exporter start error at once
// if the exporter cannot start, and the flush error if the provider cannot
// flush within flushTimeout.
func (s *providerStarter) Start(ctx context.Context) error {
	if !s.started.CompareAndSwap(false, true) {
		return errAlreadyStarted
	}
	if s.exporter != nil {
		if err := s.exporter.Start(ctx); err != nil {
			_ = s.flush()
			return err
		}
	}
	<-ctx.Done()
	return s.flush()
}

// flush shuts the provider down on a fresh deadline. The caller's context is
// canceled by the time this runs, so it cannot bound the flush itself.
func (s *providerStarter) flush() error {
	ctx, cancel := context.WithTimeout(context.Background(), flushTimeout)
	defer cancel()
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
// configured exporter. Start on the returned starter blocks until its context is
// done, so run it in a goroutine. Unknown exporter types and OTLP header lists
// that fail to parse yield a no-op provider; callers should validate the
// configuration with the config loader first so malformed values are reported there.
//
// Panics: NewTracerProvider panics when the stdout or file exporter cannot be
// created (see stdOutTracerProviderOpts and fileTracerExporterOpts). This is
// intentional: a service whose tracing cannot be set up must stop at startup
// rather than run without the tracing it was configured for.
func NewTracerProvider(config *Configuration) (trace.TracerProvider, Starter) {
	var opts []sdktrace.TracerProviderOption
	var exporter otlpExporter
	switch config.ExporterType {
	case "stdout":
		opts = stdOutTracerProviderOpts()
	case "file":
		opts = fileTracerExporterOpts(config)
	case "otlp_http":
		headers, err := parseHeaders(config.OtlpHeaders)
		if err != nil {
			return noop.NewTracerProvider(), &blockingStarter{}
		}
		opts, exporter = httpTracerProviderOpts(config, headers)
	case "otlp_grpc":
		headers, err := parseHeaders(config.OtlpHeaders)
		if err != nil {
			return noop.NewTracerProvider(), &blockingStarter{}
		}
		opts, exporter = grpcTracerProviderOpts(config, headers)
	default:
		return noop.NewTracerProvider(), &blockingStarter{}
	}
	tp := sdktrace.NewTracerProvider(opts...)
	return tp, newProviderStarter(tp, exporter)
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
) ([]sdktrace.TracerProviderOption, otlpExporter) {
	opts := []otlptracehttp.Option{
		otlptracehttp.WithEndpoint(config.OtlpEndpoint),
		otlptracehttp.WithHeaders(headers),
	}
	if config.insecure() {
		opts = append(opts, otlptracehttp.WithInsecure())
	}
	exporter := &gatedExporter{inner: otlptracehttp.NewUnstarted(opts...)}
	return []sdktrace.TracerProviderOption{
		sdktrace.WithSampler(sdktrace.ParentBased(
			sdktrace.TraceIDRatioBased(config.SampleRatio),
		)),
		sdktrace.WithSyncer(exporter),
	}, exporter
}

func grpcTracerProviderOpts(
	config *Configuration, headers map[string]string,
) ([]sdktrace.TracerProviderOption, otlpExporter) {
	opts := []otlptracegrpc.Option{
		otlptracegrpc.WithEndpoint(config.OtlpEndpoint),
		otlptracegrpc.WithHeaders(headers),
	}
	if config.insecure() {
		opts = append(opts, otlptracegrpc.WithInsecure())
	}
	exporter := &gatedExporter{inner: otlptracegrpc.NewUnstarted(opts...)}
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
