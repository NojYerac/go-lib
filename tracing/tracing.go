package tracing

import (
	"context"
	"errors"
	"fmt"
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

// Starter runs the lifecycle of a tracer provider and the resources it owns.
// Start blocks until ctx is done. It then flushes spans, closes the exporter's
// resources and returns ctx.Err(), or the flush or close error if one occurs.
// When the exporter cannot start, Start returns that error at once. Run Start in
// a goroutine and cancel ctx to stop it. Start may be called at most once; later
// calls return an error. There is no separate Shutdown: canceling the context is
// the only way to stop.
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
	return ctx.Err()
}

// otlpExporter is the exporter behavior the OTLP gate needs from the wrapped
// OTLP exporter.
type otlpExporter interface {
	sdktrace.SpanExporter
	Start(context.Context) error
}

// startableExporter is a span exporter that Start opens before it exports, and
// that Close releases after the provider has flushed.
type startableExporter interface {
	sdktrace.SpanExporter
	Start(context.Context) error
	Close() error
}

var errExporterNotStarted = errors.New("trace exporter not started: span dropped before Start")

// gatedExporter exports spans only after its Start has succeeded. A span can
// end before the goroutine running Start has built and started the OTLP
// exporter; exporting then would race with that setup, so such spans are
// dropped with an error instead. Start builds the exporter itself and stores it
// before it sets the started flag. ExportSpans and Shutdown read the exporter
// only after they see the flag, so they never observe a partly built exporter.
type gatedExporter struct {
	newInner func() otlpExporter
	inner    otlpExporter
	started  atomic.Bool
}

func newGatedExporter(newInner func() otlpExporter) *gatedExporter {
	return &gatedExporter{newInner: newInner}
}

// Start builds and starts the wrapped OTLP exporter. It does not wait for ctx:
// the OTLP exporter has no blocking lifecycle of its own, and the
// providerStarter does the waiting.
func (g *gatedExporter) Start(ctx context.Context) error {
	inner := g.newInner()
	if err := inner.Start(ctx); err != nil {
		return err
	}
	g.inner = inner
	g.started.Store(true)
	return nil
}

func (g *gatedExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	if !g.started.Load() {
		return errExporterNotStarted
	}
	return g.inner.ExportSpans(ctx, spans)
}

// Shutdown shuts the OTLP exporter down. It does nothing if Start never
// succeeded, so there is no exporter to shut down.
func (g *gatedExporter) Shutdown(ctx context.Context) error {
	if !g.started.Load() {
		return nil
	}
	return g.inner.Shutdown(ctx)
}

// Close does nothing: the OTLP exporter holds no resource that Start must
// release. Its connections are closed by Shutdown.
func (g *gatedExporter) Close() error {
	return nil
}

// fileExporter writes spans to a trace file. Start opens the file and Close
// releases it. Nothing is opened before Start, and the file is closed only
// after the provider has flushed, so the last spans reach it.
type fileExporter struct {
	path    string
	file    *os.File
	inner   sdktrace.SpanExporter
	started atomic.Bool
}

var _ startableExporter = (*fileExporter)(nil)

func newFileExporter(path string) *fileExporter {
	return &fileExporter{path: path}
}

// Start opens the trace file for append with mode 0600 and creates the stdout
// exporter that writes to it. It returns the open or create error at once.
func (e *fileExporter) Start(context.Context) error {
	file, err := os.OpenFile(e.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return fmt.Errorf("opening trace file: %w", err)
	}
	inner, err := stdout.New(stdout.WithWriter(file))
	if err != nil {
		_ = file.Close()
		return fmt.Errorf("creating trace file exporter: %w", err)
	}
	e.file = file
	e.inner = inner
	e.started.Store(true)
	return nil
}

func (e *fileExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	if !e.started.Load() {
		return errExporterNotStarted
	}
	return e.inner.ExportSpans(ctx, spans)
}

// Shutdown shuts the stdout exporter down. It leaves the file open: Close
// releases the file after the provider has flushed.
func (e *fileExporter) Shutdown(ctx context.Context) error {
	if !e.started.Load() {
		return nil
	}
	return e.inner.Shutdown(ctx)
}

// Close closes the trace file. It does nothing if Start never opened the file.
func (e *fileExporter) Close() error {
	if e.file == nil {
		return nil
	}
	if err := e.file.Close(); err != nil {
		return fmt.Errorf("closing trace file: %w", err)
	}
	return nil
}

// providerStarter owns the TracerProvider lifecycle. Start starts the exporter
// when there is one, blocks until ctx is done, then flushes and shuts down the
// provider and closes the exporter. The stdout exporter is synchronous and needs
// no start or close.
type providerStarter struct {
	tp       *sdktrace.TracerProvider
	exporter startableExporter // nil when the provider has no exporter to start
	started  atomic.Bool
}

var _ Starter = (*providerStarter)(nil)

func newProviderStarter(tp *sdktrace.TracerProvider, exporter startableExporter) *providerStarter {
	return &providerStarter{tp: tp, exporter: exporter}
}

// Start blocks until ctx is done. If the exporter cannot start, Start flushes the
// provider, closes the exporter and returns the start error at once. On cancel
// it returns the flush or close error if either fails, and otherwise ctx.Err().
func (s *providerStarter) Start(ctx context.Context) error {
	if !s.started.CompareAndSwap(false, true) {
		return errAlreadyStarted
	}
	if s.exporter != nil {
		if err := s.exporter.Start(ctx); err != nil {
			_ = s.flush()
			return errors.Join(err, s.exporter.Close())
		}
	}
	<-ctx.Done()
	if err := errors.Join(s.flush(), s.closeExporter()); err != nil {
		return err
	}
	return ctx.Err()
}

// flush shuts the provider down on a fresh deadline. The caller's context is
// canceled by the time this runs, so it cannot bound the flush itself.
func (s *providerStarter) flush() error {
	ctx, cancel := context.WithTimeout(context.Background(), flushTimeout)
	defer cancel()
	return s.tp.Shutdown(ctx)
}

func (s *providerStarter) closeExporter() error {
	if s.exporter == nil {
		return nil
	}
	return s.exporter.Close()
}

type Configuration struct {
	ExporterType string `config:"exporter_type" validate:"oneof=stdout file otlp_http otlp_grpc noop"`
	FilePath     string `config:"file_path" validate:"required_if=ExporterType file"`
	// OtlpEndpoint is the host:port of the collector, required by otlp_http and otlp_grpc. required_if takes
	// field/value pairs and ANDs the pairs in one tag, so each exporter type needs its own required_if.
	OtlpEndpoint string  `config:"otlp_endpoint" validate:"required_if=ExporterType otlp_http,required_if=ExporterType otlp_grpc,omitempty,hostname_port"` //nolint:lll // struct tags must be on one line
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
// Panics: NewTracerProvider panics when the stdout exporter cannot be created
// (see stdOutTracerProviderOpts). This is intentional: a service whose tracing
// cannot be set up must stop at startup rather than run without the tracing it
// was configured for. The file exporter opens its file in Start, so a trace file
// that cannot be opened is returned as Start's error, not a panic here.
func NewTracerProvider(config *Configuration) (trace.TracerProvider, Starter) {
	var opts []sdktrace.TracerProviderOption
	var exporter startableExporter
	switch config.ExporterType {
	case "stdout":
		opts = stdOutTracerProviderOpts()
	case "file":
		opts, exporter = fileTracerProviderOpts(config)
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
) ([]sdktrace.TracerProviderOption, startableExporter) {
	opts := []otlptracehttp.Option{
		otlptracehttp.WithEndpoint(config.OtlpEndpoint),
		otlptracehttp.WithHeaders(headers),
	}
	if config.insecure() {
		opts = append(opts, otlptracehttp.WithInsecure())
	}
	exporter := newGatedExporter(func() otlpExporter { return otlptracehttp.NewUnstarted(opts...) })
	return append(otlpSamplerOpts(config), sdktrace.WithSyncer(exporter)), exporter
}

func grpcTracerProviderOpts(
	config *Configuration, headers map[string]string,
) ([]sdktrace.TracerProviderOption, startableExporter) {
	opts := []otlptracegrpc.Option{
		otlptracegrpc.WithEndpoint(config.OtlpEndpoint),
		otlptracegrpc.WithHeaders(headers),
	}
	if config.insecure() {
		opts = append(opts, otlptracegrpc.WithInsecure())
	}
	exporter := newGatedExporter(func() otlpExporter { return otlptracegrpc.NewUnstarted(opts...) })
	return append(otlpSamplerOpts(config), sdktrace.WithBatcher(exporter)), exporter
}

// otlpSamplerOpts returns the parent-based sampler shared by the OTLP exporters.
func otlpSamplerOpts(config *Configuration) []sdktrace.TracerProviderOption {
	return []sdktrace.TracerProviderOption{
		sdktrace.WithSampler(sdktrace.ParentBased(
			sdktrace.TraceIDRatioBased(config.SampleRatio),
		)),
	}
}

// fileTracerProviderOpts returns the provider options for the trace file. The
// file is opened by the starter's Start, not here.
func fileTracerProviderOpts(config *Configuration) ([]sdktrace.TracerProviderOption, startableExporter) {
	exporter := newFileExporter(config.FilePath)
	return []sdktrace.TracerProviderOption{
		sdktrace.WithSyncer(exporter),
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
	}, exporter
}
