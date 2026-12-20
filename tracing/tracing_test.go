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
		// Negative check: Start must not return on its own while the context is live.
		Consistently(errCh, 200*time.Millisecond).ShouldNot(Receive())
		cancel()
		Eventually(errCh, 10*time.Second).Should(Receive(MatchError(context.Canceled)))
	}

	// rejectsSecondStart races two Start calls on one starter. Whichever claims
	// the starter first runs until cancel. The other must return the
	// already-started error at once, so the test waits for that error rather than
	// sleeping before the second call.
	rejectsSecondStart := func(build func() *tracing.Configuration) {
		_, starter := tracing.NewTracerProvider(build())
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		first := make(chan error, 1)
		second := make(chan error, 1)
		go func() {
			defer GinkgoRecover()
			first <- starter.Start(ctx)
		}()
		go func() {
			defer GinkgoRecover()
			second <- starter.Start(ctx)
		}()
		var rejected error
		var running <-chan error
		select {
		case rejected = <-first:
			running = second
		case rejected = <-second:
			running = first
		case <-time.After(10 * time.Second):
			Fail("neither Start returned an error within 10s")
		}
		Expect(rejected).To(MatchError(ContainSubstring("already started")))
		Consistently(running, 100*time.Millisecond).ShouldNot(Receive())
		cancel()
		Eventually(running, 10*time.Second).Should(Receive(MatchError(context.Canceled)))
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
			// Spans ended before Start has started the exporter may be dropped, so
			// end spans until the collector has the one under test.
			Eventually(func() string {
				_, span := tp.Tracer("tracing-test").Start(context.Background(), "span1")
				span.End()
				return httpBuff.String()
			}, 10*time.Second, 10*time.Millisecond).Should(ContainSubstring("span1"))
			cancel()
			Eventually(errCh, 10*time.Second).Should(Receive(MatchError(context.Canceled)))
			Expect(httpBuff.String()).To(And(
				ContainSubstring("User-Agent:[OTel OTLP Exporter"),
				ContainSubstring("Content-Type:[application/x-protobuf]"),
				ContainSubstring("unknown_service:tracing.test"),
				ContainSubstring("span1"),
			))
		})
		It("does not race exporter setup when spans end before Start", func() {
			tp, starter := tracing.NewTracerProvider(otlpConfig("otlp_http", httpEndpoint))
			// A second goroutine ends spans while Start builds and starts the
			// exporter. Under -race, an unsynchronized read of the exporter during
			// that setup fails this spec.
			stop := make(chan struct{})
			ended := make(chan struct{})
			go func() {
				defer GinkgoRecover()
				defer close(ended)
				for {
					select {
					case <-stop:
						return
					default:
					}
					_, span := tp.Tracer("tracing-test").Start(context.Background(), "early")
					span.End()
					// Pacing only, not synchronization: keeps the dropped-span log quiet.
					time.Sleep(100 * time.Microsecond)
				}
			}()
			errCh, cancel := runStarter(starter)
			Eventually(func() string {
				_, span := tp.Tracer("tracing-test").Start(context.Background(), "span1")
				span.End()
				return httpBuff.String()
			}, 10*time.Second, 10*time.Millisecond).Should(ContainSubstring("span1"))
			close(stop)
			<-ended
			cancel()
			Eventually(errCh, 10*time.Second).Should(Receive(MatchError(context.Canceled)))
		})
	})

	Describe("otlp_grpc", func() {
		It("reports spans without an explicit Shutdown", func() {
			expectGRPCExport(otlpConfig("otlp_grpc", grpcEndpoint), collector)
		})

		It("returns the flush error when the collector is unresponsive, within the flush timeout", func() {
			ln, err := net.Listen("tcp4", "127.0.0.1:0")
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(ln.Close)
			// accepted signals that the exporter dialed in, so an export is in flight.
			accepted := make(chan struct{}, 1)
			go func() {
				defer GinkgoRecover()
				// Accept connections and never answer, so the export hangs.
				for {
					conn, err := ln.Accept()
					if err != nil {
						return
					}
					select {
					case accepted <- struct{}{}:
					default:
					}
					defer conn.Close()
				}
			}()
			tp, starter := tracing.NewTracerProvider(otlpConfig("otlp_grpc", ln.Addr().String()))
			errCh, cancel := runStarter(starter)
			Eventually(func() bool {
				_, span := tp.Tracer("tracing-test").Start(context.Background(), "span1")
				span.End()
				select {
				case <-accepted:
					return true
				default:
					return false
				}
			}, 10*time.Second, 10*time.Millisecond).Should(BeTrue())
			start := time.Now()
			cancel()
			// The flush error must be reported, not the plain cancel: a bare
			// context.Canceled would mean the flush error was swallowed.
			var flushErr error
			Eventually(errCh, 10*time.Second).Should(Receive(&flushErr))
			Expect(flushErr).To(HaveOccurred())
			Expect(flushErr).NotTo(MatchError(context.Canceled))
			Expect(time.Since(start)).To(BeNumerically("<", 7*time.Second))
		})

		It("returns context.Canceled and flushes spans on cancel without any other call", func() {
			expectGRPCExport(otlpConfig("otlp_grpc", grpcEndpoint), collector)
		})
	})
})

// expectGRPCExport starts a provider for cfg, ends spans until the collector has
// received an export, then cancels Start and checks it returns context.Canceled.
// Spans ended before Start has started the exporter are dropped, so the spans
// are ended in a loop rather than once.
func expectGRPCExport(cfg *tracing.Configuration, collector *traceCollector) {
	tp, starter := tracing.NewTracerProvider(cfg)
	errCh, cancel := runStarter(starter)
	Eventually(func() int {
		_, span := tp.Tracer("tracing-test").Start(context.Background(), "span1")
		span.End()
		return collector.count()
	}, 10*time.Second, 10*time.Millisecond).Should(BeNumerically(">", 0))
	cancel()
	Eventually(errCh, 10*time.Second).Should(Receive(MatchError(context.Canceled)))
}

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
