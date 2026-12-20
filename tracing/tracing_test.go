package tracing_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/nojyerac/go-lib/tracing"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/grpc"
)

// exporterFile is the file exporter type name.
const exporterFile = "file"

// runStarter calls Start in a goroutine. The channel receives Start's result;
// calling cancel stops Start and lets it return.
func runStarter(starter tracing.Starter) (<-chan error, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		defer GinkgoRecover()
		errCh <- starter.Start(ctx)
	}()
	return errCh, cancel
}

var _ = Describe("Starter", func() {
	var (
		httpBuff     *syncBuffer
		httpSrv      *http.Server
		httpEndpoint string
		collector    *traceCollector
		grpcSrv      *grpc.Server
		grpcEndpoint string
	)
	BeforeEach(func() {
		httpBuff = &syncBuffer{}
		httpSrv, httpEndpoint = startHTTPCollector(httpBuff)
		collector = &traceCollector{}
		grpcSrv, grpcEndpoint = startGRPCCollector(collector)
	})
	AfterEach(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		Expect(httpSrv.Shutdown(ctx)).To(Succeed())
		grpcSrv.Stop()
	})

	otlpConfig := func(exporterType, endpoint string) *tracing.Configuration {
		return &tracing.Configuration{
			ExporterType: exporterType,
			OtlpEndpoint: endpoint,
			SampleRatio:  1,
		}
	}

	// starterConfigs builds one configuration per starter type. The file entry
	// uses a temporary path that Start creates.
	starterConfigs := []any{
		Entry("noop", func() *tracing.Configuration {
			return &tracing.Configuration{ExporterType: "noop"}
		}),
		Entry("stdout", func() *tracing.Configuration {
			return &tracing.Configuration{ExporterType: "stdout", SampleRatio: 1}
		}),
		Entry("file", func() *tracing.Configuration {
			return &tracing.Configuration{
				ExporterType: exporterFile,
				FilePath:     GinkgoT().TempDir() + "/trace.json",
				SampleRatio:  1,
			}
		}),
		Entry("otlp_http", func() *tracing.Configuration {
			return otlpConfig("otlp_http", httpEndpoint)
		}),
		Entry("otlp_grpc", func() *tracing.Configuration {
			return otlpConfig("otlp_grpc", grpcEndpoint)
		}),
	}

	blocksUntilCanceled := func(build func() *tracing.Configuration) {
		_, starter := tracing.NewTracerProvider(build())
		errCh, cancel := runStarter(starter)
		Consistently(errCh, 200*time.Millisecond).ShouldNot(Receive())
		cancel()
		Eventually(errCh, 10*time.Second).Should(Receive(MatchError(context.Canceled)))
	}
	rejectsSecondStart := func(build func() *tracing.Configuration) {
		_, starter := tracing.NewTracerProvider(build())
		errCh, cancel := runStarter(starter)
		defer cancel()
		// Let the first Start claim the starter before the second call.
		time.Sleep(100 * time.Millisecond)
		Expect(starter.Start(context.Background())).NotTo(Succeed())
		cancel()
		Eventually(errCh, 10*time.Second).Should(Receive(MatchError(context.Canceled)))
	}

	DescribeTable("Start blocks until the context is canceled, then returns context.Canceled",
		append([]any{blocksUntilCanceled}, starterConfigs...)...)

	DescribeTable("rejects a second Start call",
		append([]any{rejectsSecondStart}, starterConfigs...)...)

	Describe("otlp_http", func() {
		// The HTTP exporter is a synchronous syncer, so spans reach the collector
		// on End. This spec is a regression guard: it passes on main too, and does
		// not prove the new lifecycle.
		It("reports spans without an explicit Shutdown", func() {
			tp, starter := tracing.NewTracerProvider(otlpConfig("otlp_http", httpEndpoint))
			errCh, cancel := runStarter(starter)
			time.Sleep(100 * time.Millisecond) // spans ended before Start are dropped
			_, span := tp.Tracer("tracing-test").Start(context.Background(), "span1")
			span.End()
			cancel()
			Eventually(errCh, 10*time.Second).Should(Receive(MatchError(context.Canceled)))
			Expect(httpBuff.String()).To(And(
				ContainSubstring("User-Agent:[OTel OTLP Exporter"),
				ContainSubstring("Content-Type:[application/x-protobuf]"),
				ContainSubstring("unknown_service:tracing.test"),
				ContainSubstring("span1"),
			))
		})
	})

	Describe("otlp_grpc", func() {
		It("reports spans without an explicit Shutdown", func() {
			tp, starter := tracing.NewTracerProvider(otlpConfig("otlp_grpc", grpcEndpoint))
			errCh, cancel := runStarter(starter)
			time.Sleep(100 * time.Millisecond) // readiness: Start must start the exporter first
			_, span := tp.Tracer("tracing-test").Start(context.Background(), "span1")
			span.End()
			cancel()
			Eventually(errCh, 10*time.Second).Should(Receive(MatchError(context.Canceled)))
			Eventually(collector.count, 5*time.Second).Should(BeNumerically(">", 0))
		})

		It("returns the flush error when the collector is unresponsive, within the flush timeout", func() {
			ln, err := net.Listen("tcp4", "127.0.0.1:0")
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(ln.Close)
			go func() {
				defer GinkgoRecover()
				// Accept connections and never answer, so the export hangs.
				for {
					conn, err := ln.Accept()
					if err != nil {
						return
					}
					defer conn.Close()
				}
			}()
			tp, starter := tracing.NewTracerProvider(otlpConfig("otlp_grpc", ln.Addr().String()))
			errCh, cancel := runStarter(starter)
			time.Sleep(100 * time.Millisecond) // readiness: Start must start the exporter first
			_, span := tp.Tracer("tracing-test").Start(context.Background(), "span1")
			span.End()
			start := time.Now()
			cancel()
			Eventually(errCh, 10*time.Second).Should(Receive(HaveOccurred()))
			Expect(time.Since(start)).To(BeNumerically("<", 7*time.Second))
		})

		It("returns nil and flushes spans on cancel without any other call", func() {
			tp, starter := tracing.NewTracerProvider(otlpConfig("otlp_grpc", grpcEndpoint))
			errCh, cancel := runStarter(starter)
			time.Sleep(100 * time.Millisecond) // readiness: Start must start the exporter first
			_, span := tp.Tracer("tracing-test").Start(context.Background(), "span1")
			span.End()
			cancel()
			Eventually(errCh, 10*time.Second).Should(Receive(MatchError(context.Canceled)))
			Eventually(collector.count, 5*time.Second).Should(BeNumerically(">", 0))
		})
	})
})

// syncBuffer is a bytes.Buffer safe for concurrent use: the mock OTLP server
// writes from its handler goroutine while the test reads and resets it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func startHTTPCollector(buff *syncBuffer) (srv *http.Server, endpoint string) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	Expect(err).NotTo(HaveOccurred())
	srv = mockOtlpSrv(buff)
	go func() {
		defer GinkgoRecover()
		if err := srv.Serve(listener); err != nil {
			Expect(err).To(MatchError(http.ErrServerClosed))
		}
	}()
	return srv, listener.Addr().String()
}

func startGRPCCollector(collector *traceCollector) (srv *grpc.Server, endpoint string) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	Expect(err).NotTo(HaveOccurred())
	srv = grpc.NewServer()
	coltracepb.RegisterTraceServiceServer(srv, collector)
	go func() {
		defer GinkgoRecover()
		_ = srv.Serve(listener)
	}()
	return srv, listener.Addr().String()
}

func mockOtlpSrv(buff *syncBuffer) *http.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(buff, "received request: %+v\n", r)
		bodyBytes, _ := io.ReadAll(r.Body)
		defer r.Body.Close()
		fmt.Fprintf(buff, "body: %s\n", string(bodyBytes))
		_, _ = w.Write([]byte("ok"))
	})
	return &http.Server{
		Handler:                      mux,
		DisableGeneralOptionsHandler: true,
		ReadHeaderTimeout:            time.Second,
	}
}
