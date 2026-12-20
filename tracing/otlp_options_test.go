package tracing_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/nojyerac/go-lib/tracing"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

// traceCollector is a minimal OTLP/gRPC trace service that counts exports and
// records the metadata of the most recent one.
type traceCollector struct {
	coltracepb.UnimplementedTraceServiceServer
	mu       sync.Mutex
	requests int
	md       metadata.MD
}

func (c *traceCollector) Export(
	ctx context.Context, _ *coltracepb.ExportTraceServiceRequest,
) (*coltracepb.ExportTraceServiceResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requests++
	c.md, _ = metadata.FromIncomingContext(ctx)
	return &coltracepb.ExportTraceServiceResponse{}, nil
}

func (c *traceCollector) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.requests
}

func (c *traceCollector) header(key string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.md.Get(key)
}

const (
	otlpHTTP    = "otlp_http"
	otlpGRPC    = "otlp_grpc"
	testHeaders = "authorization=Bearer abc, x-tenant=acme"
)

// errStartNotReturned is returned by exportOnce when Start does not return
// after cancel. It is distinct from context.DeadlineExceeded, which Start itself
// can return.
var errStartNotReturned = errors.New("exportOnce: Start did not return within 10s of cancel")

// exportOnce starts the provider for cfg, ends one span, then cancels Start and
// waits for it to return. It returns Start's result, which is context.Canceled
// after a clean stop. The provider is shut down by Start itself; the helper does
// no shutdown of its own.
func exportOnce(cfg *tracing.Configuration) error {
	tp, starter := tracing.NewTracerProvider(cfg)
	errCh, cancel := runStarter(starter)
	defer cancel()
	// Readiness: a span ended before Start has started the exporter is dropped.
	time.Sleep(100 * time.Millisecond)
	_, span := tp.Tracer("tracing-test").Start(context.Background(), "span1")
	// The HTTP exporter is a synchronous syncer and may block on retries against
	// a failing endpoint, so End runs in the background.
	go func() {
		defer GinkgoRecover()
		span.End()
	}()
	// Give the export time to be handed to the exporter before Start is canceled.
	// End has no observable completion for a retrying HTTP export, so this is a
	// bounded wait, not a condition.
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case err := <-errCh:
		return err
	case <-time.After(10 * time.Second):
		return errStartNotReturned
	}
}

var _ = Describe("OTLP export options", func() {
	Describe(otlpHTTP, func() {
		var (
			buff     *syncBuffer
			srv      *http.Server
			endpoint string
		)
		BeforeEach(func() {
			buff = &syncBuffer{}
			srv, endpoint = startHTTPCollector(buff)
		})
		AfterEach(func() {
			shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			Expect(srv.Shutdown(shutdownCtx)).To(Succeed())
		})

		It("exports in cleartext when insecure is unset", func() {
			Expect(exportOnce(&tracing.Configuration{
				ExporterType: otlpHTTP, OtlpEndpoint: endpoint, SampleRatio: 1,
			})).To(MatchError(context.Canceled))
			Eventually(buff.String, 5*time.Second, 10*time.Millisecond).Should(ContainSubstring("span1"))
		})

		It("exports in cleartext when insecure is true", func() {
			insecure := true
			Expect(exportOnce(&tracing.Configuration{
				ExporterType: otlpHTTP, OtlpEndpoint: endpoint, SampleRatio: 1, Insecure: &insecure,
			})).To(MatchError(context.Canceled))
			Eventually(buff.String, 5*time.Second, 10*time.Millisecond).Should(ContainSubstring("span1"))
		})

		It("does not export in cleartext when insecure is false", func() {
			insecure := false
			_ = exportOnce(&tracing.Configuration{
				ExporterType: otlpHTTP, OtlpEndpoint: endpoint, SampleRatio: 1, Insecure: &insecure,
			})
			// The plaintext mock server cannot complete a TLS handshake, so no span arrives.
			Consistently(buff.String, 2*time.Second, 100*time.Millisecond).ShouldNot(ContainSubstring("span1"))
		})

		It("sends configured headers", func() {
			Expect(exportOnce(&tracing.Configuration{
				ExporterType: otlpHTTP, OtlpEndpoint: endpoint, SampleRatio: 1,
				OtlpHeaders: testHeaders,
			})).To(MatchError(context.Canceled))
			Eventually(buff.String, 5*time.Second, 10*time.Millisecond).Should(And(
				ContainSubstring("Authorization:[Bearer abc]"),
				ContainSubstring("X-Tenant:[acme]"),
			))
		})
	})

	Describe(otlpGRPC, func() {
		var (
			collector *traceCollector
			server    *grpc.Server
			endpoint  string
		)
		BeforeEach(func() {
			collector = &traceCollector{}
			listener, err := net.Listen("tcp4", "127.0.0.1:0")
			Expect(err).NotTo(HaveOccurred())
			endpoint = listener.Addr().String()
			server = grpc.NewServer()
			coltracepb.RegisterTraceServiceServer(server, collector)
			go func() {
				defer GinkgoRecover()
				_ = server.Serve(listener)
			}()
		})
		AfterEach(func() {
			server.Stop()
		})

		It("exports in cleartext when insecure is unset", func() {
			Expect(exportOnce(&tracing.Configuration{
				ExporterType: otlpGRPC, OtlpEndpoint: endpoint, SampleRatio: 1,
			})).To(MatchError(context.Canceled))
			Eventually(collector.count, 5*time.Second).Should(BeNumerically(">", 0))
		})

		It("does not export in cleartext when insecure is false", func() {
			insecure := false
			_ = exportOnce(&tracing.Configuration{
				ExporterType: otlpGRPC, OtlpEndpoint: endpoint, SampleRatio: 1, Insecure: &insecure,
			})
			// The plaintext collector cannot complete a TLS handshake, so nothing is received.
			Consistently(collector.count, 500*time.Millisecond).Should(BeZero())
		})

		It("sends configured headers", func() {
			Expect(exportOnce(&tracing.Configuration{
				ExporterType: otlpGRPC, OtlpEndpoint: endpoint, SampleRatio: 1,
				OtlpHeaders: testHeaders,
			})).To(MatchError(context.Canceled))
			Eventually(func() []string { return collector.header("x-tenant") }, 5*time.Second).
				Should(ConsistOf("acme"))
			Expect(collector.header("authorization")).To(ConsistOf("Bearer abc"))
		})
	})

	DescribeTable("rejects malformed headers without panicking",
		func(exporterType, headers string) {
			cfg := &tracing.Configuration{
				ExporterType: exporterType, OtlpEndpoint: "127.0.0.1:1", SampleRatio: 1, OtlpHeaders: headers,
			}
			Expect(func() {
				tp, starter := tracing.NewTracerProvider(cfg)
				Expect(tp).NotTo(BeNil())
				errCh, cancel := runStarter(starter)
				defer cancel()
				cancel()
				Eventually(errCh, 10*time.Second).Should(Receive(MatchError(context.Canceled)))
			}).NotTo(Panic())
		},
		Entry("otlp_http without value", otlpHTTP, "novalue"),
		Entry("otlp_http with empty key", otlpHTTP, "=v"),
		Entry("otlp_http with empty value", otlpHTTP, "k="),
		Entry("otlp_grpc without value", otlpGRPC, "novalue"),
		Entry("otlp_grpc with empty key", otlpGRPC, "=v"),
		Entry("otlp_grpc with empty value", otlpGRPC, "k="),
	)
})
