package tracing_test

import (
	"context"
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
	// unreachableEndpoint is a port nothing listens on; no span is sent to it.
	unreachableEndpoint = "127.0.0.1:1"
)

var _ = Describe("OTLP export options", func() {
	var ctx context.Context

	BeforeEach(func() {
		ctx = context.Background()
	})

	Describe(otlpHTTP, func() {
		var (
			buff     *syncBuffer
			srv      *http.Server
			endpoint string
		)
		BeforeEach(func() {
			buff = &syncBuffer{}
			listener, err := net.Listen("tcp4", "127.0.0.1:0")
			Expect(err).NotTo(HaveOccurred())
			endpoint = listener.Addr().String()
			srv = mockOtlpSrv(buff)
			go func() {
				defer GinkgoRecover()
				if err := srv.Serve(listener); err != nil {
					Expect(err).To(MatchError(http.ErrServerClosed))
				}
			}()
		})
		AfterEach(func() {
			shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			Expect(srv.Shutdown(shutdownCtx)).To(Succeed())
		})

		// export starts a provider for cfg, sends one span, and returns the starter.
		export := func(cfg *tracing.Configuration) tracing.Starter {
			tp, starter := tracing.NewTracerProvider(cfg)
			Expect(starter.Start(ctx)).To(Succeed())
			// Span.End blocks on the synchronous HTTP exporter while it retries a failed
			// export, so it runs in the background and callers observe the result on the mock server.
			go func() {
				defer GinkgoRecover()
				_, span := tp.Tracer("tracing-test").Start(ctx, "span1")
				span.End()
			}()
			return starter
		}

		It("exports in cleartext when insecure is unset", func() {
			export(&tracing.Configuration{
				ExporterType: otlpHTTP, OtlpEndpoint: endpoint, SampleRatio: 1,
			})
			Eventually(buff.String, 5*time.Second, 10*time.Millisecond).Should(ContainSubstring("span1"))
		})

		It("exports in cleartext when insecure is true", func() {
			insecure := true
			export(&tracing.Configuration{
				ExporterType: otlpHTTP, OtlpEndpoint: endpoint, SampleRatio: 1, Insecure: &insecure,
			})
			Eventually(buff.String, 5*time.Second, 10*time.Millisecond).Should(ContainSubstring("span1"))
		})

		It("does not export in cleartext when insecure is false", func() {
			insecure := false
			starter := export(&tracing.Configuration{
				ExporterType: otlpHTTP, OtlpEndpoint: endpoint, SampleRatio: 1, Insecure: &insecure,
			})
			// The plaintext mock server cannot complete a TLS handshake, so no span arrives.
			Consistently(buff.String, 2*time.Second, 100*time.Millisecond).ShouldNot(ContainSubstring("span1"))
			shutdownCtx, cancel := context.WithTimeout(ctx, time.Second)
			defer cancel()
			_ = starter.Shutdown(shutdownCtx)
		})

		It("sends configured headers", func() {
			export(&tracing.Configuration{
				ExporterType: otlpHTTP, OtlpEndpoint: endpoint, SampleRatio: 1,
				OtlpHeaders: testHeaders,
			})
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

		// export starts a provider for cfg, sends one span, and shuts down with the
		// starter only. The starter owns the provider, so Shutdown flushes the batch
		// span processor before stopping the exporter.
		export := func(cfg *tracing.Configuration, flushTimeout time.Duration) error {
			tp, starter := tracing.NewTracerProvider(cfg)
			Expect(starter.Start(ctx)).To(Succeed())
			_, span := tp.Tracer("tracing-test").Start(ctx, "span1")
			span.End()
			shutdownCtx, cancel := context.WithTimeout(ctx, flushTimeout)
			defer cancel()
			return starter.Shutdown(shutdownCtx)
		}

		It("exports in cleartext when insecure is unset", func() {
			Expect(export(&tracing.Configuration{
				ExporterType: otlpGRPC, OtlpEndpoint: endpoint, SampleRatio: 1,
			}, 10*time.Second)).To(Succeed())
			Eventually(collector.count, 5*time.Second).Should(BeNumerically(">", 0))
		})

		It("does not export in cleartext when insecure is false", func() {
			insecure := false
			_ = export(&tracing.Configuration{
				ExporterType: otlpGRPC, OtlpEndpoint: endpoint, SampleRatio: 1, Insecure: &insecure,
			}, 2*time.Second)
			// The plaintext collector cannot complete a TLS handshake, so nothing is received.
			Consistently(collector.count, 500*time.Millisecond).Should(BeZero())
		})

		It("sends configured headers", func() {
			Expect(export(&tracing.Configuration{
				ExporterType: otlpGRPC, OtlpEndpoint: endpoint, SampleRatio: 1,
				OtlpHeaders: testHeaders,
			}, 10*time.Second)).To(Succeed())
			Eventually(func() []string { return collector.header("x-tenant") }, 5*time.Second).
				Should(ConsistOf("acme"))
			Expect(collector.header("authorization")).To(ConsistOf("Bearer abc"))
		})
	})

	DescribeTable("rejects malformed headers without panicking",
		func(exporterType, headers string) {
			cfg := &tracing.Configuration{
				ExporterType: exporterType, OtlpEndpoint: unreachableEndpoint, SampleRatio: 1, OtlpHeaders: headers,
			}
			Expect(func() {
				tp, starter := tracing.NewTracerProvider(cfg)
				Expect(tp).NotTo(BeNil())
				Expect(starter.Start(ctx)).To(Succeed())
				Expect(starter.Shutdown(ctx)).To(Succeed())
			}).NotTo(Panic())
		},
		Entry("otlp_http without value", otlpHTTP, "novalue"),
		Entry("otlp_http with empty key", otlpHTTP, "=v"),
		Entry("otlp_http with empty value", otlpHTTP, "k="),
		Entry("otlp_grpc without value", otlpGRPC, "novalue"),
		Entry("otlp_grpc with empty key", otlpGRPC, "=v"),
		Entry("otlp_grpc with empty value", otlpGRPC, "k="),
	)

	It("returns nil when Shutdown is called again on an OTLP starter", func() {
		for _, exporterType := range []string{otlpHTTP, otlpGRPC} {
			_, starter := tracing.NewTracerProvider(&tracing.Configuration{
				ExporterType: exporterType, OtlpEndpoint: unreachableEndpoint, SampleRatio: 1,
			})
			Expect(starter.Start(ctx)).To(Succeed())
			Expect(starter.Shutdown(ctx)).To(Succeed())
			Expect(starter.Shutdown(ctx)).To(Succeed())
		}
	})
})
