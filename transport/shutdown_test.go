package transport_test

import (
	"context"
	"errors"
	"io"
	"net"
	nethttp "net/http"
	"sync"
	"time"

	"github.com/nojyerac/go-lib/log"
	. "github.com/nojyerac/go-lib/transport"
	libgrpc "github.com/nojyerac/go-lib/transport/grpc"
	"github.com/nojyerac/go-lib/transport/http"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	pb "google.golang.org/grpc/examples/features/proto/echo"
)

// gate holds a request handler open until the spec releases it.
type gate struct {
	entered chan struct{}
	release chan struct{}
	open    func()
}

func newGate() *gate {
	g := &gate{entered: make(chan struct{}), release: make(chan struct{})}
	g.open = sync.OnceFunc(func() { close(g.release) })
	return g
}

// wait ignores the request context, like a hung handler would.
func (g *gate) wait() {
	close(g.entered)
	<-g.release
}

type gatedEchoSrv struct {
	pb.UnimplementedEchoServer
	gate *gate
}

func (e *gatedEchoSrv) UnaryEcho(_ context.Context, req *pb.EchoRequest) (*pb.EchoResponse, error) {
	e.gate.wait()
	return &pb.EchoResponse{Message: req.Message}, nil
}

func gatedHTTP(g *gate) Option {
	h := http.NewServer(&http.Configuration{})
	h.HandleFunc("GET /slow", func(w nethttp.ResponseWriter, _ *nethttp.Request) {
		g.wait()
		_, _ = w.Write([]byte(testEchoMessage))
	})
	return WithHTTP(h)
}

func gatedGRPC(g *gate) Option {
	return WithGRPC(libgrpc.NewServer(
		func(s *grpc.Server) { pb.RegisterEchoServer(s, &gatedEchoSrv{gate: g}) },
		grpc.Creds(insecure.NewCredentials()), //nolint:gosec //testing
	))
}

func callHTTP(addr string) error {
	client := nethttp.Client{Transport: &nethttp.Transport{}}
	res, err := client.Get("http://" + addr + "/api/slow")
	if err != nil {
		return err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	if string(body) != testEchoMessage {
		return errors.New("unexpected body: " + string(body))
	}
	return nil
}

func callGRPC(addr string) error {
	cc, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer cc.Close()
	_, err = pb.NewEchoClient(cc).UnaryEcho(context.Background(), &pb.EchoRequest{Message: testEchoMessage})
	return err
}

// localConfig is a hand-built configuration: its timeouts are all zero.
func localConfig() *Configuration {
	return &Configuration{NoTLS: true, Hostname: "127.0.0.1", Port: "0"}
}

// startServer runs a server on a free port. The returned channel receives the
// result of Start.
func startServer(ctx context.Context, config *Configuration, opts ...Option) (addr string, started <-chan error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	Expect(err).NotTo(HaveOccurred())
	s, err := NewServer(config, append(opts, WithListener(listener))...)
	Expect(err).NotTo(HaveOccurred())

	result := make(chan error, 1)
	go func() { result <- s.Start(ctx) }()
	return listener.Addr().String(), result
}

func call(f func(string) error, addr string) <-chan error {
	result := make(chan error, 1)
	go func() { result <- f(addr) }()
	return result
}

var _ = Describe("transport shutdown", func() {
	var (
		ctx    context.Context
		cancel context.CancelFunc
		held   *gate
	)
	BeforeEach(func() {
		ctx, cancel = context.WithCancel(log.WithLogger(context.Background(), log.NewLogger(log.TestConfig)))
		held = newGate()
		DeferCleanup(cancel)
		DeferCleanup(held.open)
	})

	DescribeTable("waits for an in-flight request before Start returns",
		func(handler func(*gate) Option, request func(string) error) {
			addr, started := startServer(ctx, localConfig(), handler(held))
			response := call(request, addr)
			Eventually(held.entered).Should(BeClosed())

			cancel()
			Consistently(started, 300*time.Millisecond).ShouldNot(Receive())

			held.open()
			Eventually(response).Should(Receive(BeNil()))
			Eventually(started).Should(Receive(BeNil()))
		},
		Entry("HTTP", gatedHTTP, callHTTP),
		Entry("gRPC", gatedGRPC, callGRPC),
	)

	DescribeTable("closes a hung request when the shutdown timeout expires",
		func(handler func(*gate) Option, request func(string) error) {
			config := localConfig()
			config.ShutdownTimeout = 200 * time.Millisecond
			addr, started := startServer(ctx, config, handler(held))
			response := call(request, addr)
			Eventually(held.entered).Should(BeClosed())

			cancel()
			Eventually(started, 2*time.Second).Should(Receive(BeNil()))
			Eventually(response).Should(Receive(HaveOccurred()))
		},
		Entry("HTTP", gatedHTTP, callHTTP),
		Entry("gRPC", gatedGRPC, callGRPC),
	)

	It("waits for HTTP and gRPC requests served together", func() {
		heldGRPC := newGate()
		DeferCleanup(heldGRPC.open)
		addr, started := startServer(ctx, localConfig(), gatedHTTP(held), gatedGRPC(heldGRPC))
		httpResponse := call(callHTTP, addr)
		grpcResponse := call(callGRPC, addr)
		Eventually(held.entered).Should(BeClosed())
		Eventually(heldGRPC.entered).Should(BeClosed())

		cancel()
		held.open()
		Eventually(httpResponse).Should(Receive(BeNil()))
		Consistently(started, 300*time.Millisecond).ShouldNot(Receive())

		heldGRPC.open()
		Eventually(grpcResponse).Should(Receive(BeNil()))
		Eventually(started).Should(Receive(BeNil()))
	})

	It("is not held up by a connection that has sent nothing", func() {
		addr, started := startServer(ctx, localConfig(), gatedHTTP(held), gatedGRPC(newGate()))
		conn, err := net.Dial("tcp", addr)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(conn.Close)
		time.Sleep(100 * time.Millisecond)

		cancel()
		Eventually(started, 2*time.Second).Should(Receive(BeNil()))
	})

	It("waits ForceStopTimeout for a gRPC server that does not stop", func() {
		config := localConfig()
		config.ShutdownTimeout = 100 * time.Millisecond
		config.ForceStopTimeout = 2 * time.Second
		addr, started := startServer(ctx, config, gatedGRPC(held))

		// A client that sends the HTTP/2 preface and nothing else stays in the
		// gRPC handshake, which both GracefulStop and Stop wait for.
		conn, err := net.Dial("tcp", addr)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(conn.Close)
		_, err = conn.Write([]byte("PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"))
		Expect(err).NotTo(HaveOccurred())
		// Only the gRPC server writes to this connection, and its first frame is
		// SETTINGS (type 4): once that arrives, the handshake has begun.
		header := make([]byte, 9)
		Expect(conn.SetReadDeadline(time.Now().Add(3 * time.Second))).To(Succeed())
		_, err = io.ReadFull(conn, header)
		Expect(err).NotTo(HaveOccurred())
		Expect(header[3]).To(Equal(byte(4)))

		cancel()
		Consistently(started, 1500*time.Millisecond).ShouldNot(Receive())
		Eventually(started, 3*time.Second).Should(Receive(BeNil()))
	})

	It("closes a connection that sends no headers within ReadHeaderTimeout", func() {
		config := localConfig()
		config.ReadHeaderTimeout = 200 * time.Millisecond
		addr, _ := startServer(ctx, config, gatedHTTP(held))

		conn, err := net.Dial("tcp", addr)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(conn.Close)
		_, err = conn.Write([]byte("GET /api/slow HTTP/1.1\r\n"))
		Expect(err).NotTo(HaveOccurred())

		Expect(conn.SetReadDeadline(time.Now().Add(3 * time.Second))).To(Succeed())
		_, err = io.ReadAll(conn)
		Expect(err).NotTo(HaveOccurred(), "the server should close the connection")
	})
})
