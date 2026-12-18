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
)

var _ = Describe("", func() {
	It("", func() {
		Expect(true).To(BeTrue())
	})
	Describe("otlp", func() {
		var (
			srv          *http.Server
			buff         *syncBuffer
			listener     net.Listener
			otlpEndpoint string
		)
		BeforeEach(func() {
			buff = &syncBuffer{}
			var err error
			listener, err = net.Listen("tcp4", "127.0.0.1:0")
			Expect(err).NotTo(HaveOccurred())
			otlpEndpoint = listener.Addr().String()
			srv = mockOtlpSrv(buff)
			go func() {
				defer GinkgoRecover()
				if err := srv.Serve(listener); err != nil {
					Expect(err).To(MatchError(http.ErrServerClosed))
				}
			}()
		})
		AfterEach(func() {
			buff.Reset()
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			err := srv.Shutdown(ctx)
			Expect(err).NotTo(HaveOccurred())
		})
		It("is testable", func() {
			req, err := http.NewRequest("GET", fmt.Sprintf("http://%s/v1", otlpEndpoint), http.NoBody)
			Expect(err).NotTo(HaveOccurred())
			res, err := http.DefaultClient.Do(req)
			Expect(err).NotTo(HaveOccurred())
			defer res.Body.Close()
			Expect(res.StatusCode).To(Equal(http.StatusOK))
		})
		Describe("tracing", func() {
			It("reports spans", func() {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				tp, starter := tracing.NewTracerProvider(&tracing.Configuration{
					ExporterType: "otlp_http",
					OtlpEndpoint: otlpEndpoint,
					SampleRatio:  1,
				})
				err := starter.Start(ctx)
				Expect(err).NotTo(HaveOccurred())
				tracer := tp.Tracer("tracing-test")
				for i := 0; i < 512; i++ {
					ctx1, span1 := tracer.Start(ctx, "span1")
					_, span2 := tracer.Start(ctx1, "span2")
					span2.End()
					span1.End()
				}
				Eventually(buff.String, 5*time.Second, 10*time.Millisecond).Should(ContainSubstring("span1"))
				err = starter.Shutdown(ctx)
				Expect(err).NotTo(HaveOccurred())
				Expect(buff.String()).To(And(
					ContainSubstring("User-Agent:[OTel OTLP Exporter"),
					ContainSubstring("Content-Type:[application/x-protobuf]"),
					ContainSubstring("unknown_service:tracing.test"),
					ContainSubstring("span1"),
				))
			})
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

func (b *syncBuffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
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
