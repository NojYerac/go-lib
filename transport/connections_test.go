package transport_test

import (
	"context"
	"errors"
	"io"
	"net"
	nethttp "net/http"
	"time"

	"github.com/nojyerac/go-lib/log"
	. "github.com/nojyerac/go-lib/transport"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var errAccept = errors.New("accept failed")

// failingListener reports errAccept, rather than net.ErrClosed, once fail has
// closed it.
type failingListener struct {
	net.Listener
	failed chan struct{}
}

func (l *failingListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		select {
		case <-l.failed:
			return nil, errAccept
		default:
		}
	}
	return conn, err
}

func (l *failingListener) fail() {
	close(l.failed)
	Expect(l.Listener.Close()).To(Succeed())
}

var _ = Describe("transport connections", func() {
	var (
		ctx    context.Context
		cancel context.CancelFunc
		config *Configuration
	)
	BeforeEach(func() {
		ctx, cancel = context.WithCancel(log.WithLogger(context.Background(), log.NewLogger(log.TestConfig)))
		DeferCleanup(cancel)
		config = localConfig()
		config.ReadHeaderTimeout = 200 * time.Millisecond
	})

	dial := func(addr, send string) net.Conn {
		conn, err := net.Dial("tcp", addr)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(conn.Close)
		_, err = conn.Write([]byte(send))
		Expect(err).NotTo(HaveOccurred())
		return conn
	}

	DescribeTable("closes a connection that does not say which protocol it speaks",
		func(send string) {
			addr, _ := startServer(ctx, config, gatedHTTP(newGate()), gatedGRPC(newGate()))
			conn := dial(addr, send)

			Expect(conn.SetReadDeadline(time.Now().Add(3 * time.Second))).To(Succeed())
			_, err := io.ReadAll(conn)
			Expect(err).NotTo(HaveOccurred(), "the server should close the connection")
		},
		Entry("nothing sent", ""),
		Entry("part of the HTTP/2 preface sent", "PRI * HT"),
	)

	It("reports a listener error while a connection has sent nothing", func() {
		tcp, err := net.Listen("tcp", "127.0.0.1:0")
		Expect(err).NotTo(HaveOccurred())
		listener := &failingListener{Listener: tcp, failed: make(chan struct{})}
		s, err := NewServer(config, gatedHTTP(newGate()), WithListener(listener))
		Expect(err).NotTo(HaveOccurred())
		started := make(chan error, 1)
		go func() { started <- s.Start(ctx) }()

		dial(tcp.Addr().String(), "")
		// Connections are accepted in order, so once this request has been
		// answered the silent connection has been accepted too.
		Expect(callLive(tcp.Addr().String())).To(Succeed())

		listener.fail()
		Eventually(started, 3*time.Second).Should(Receive(MatchError(errAccept)))
	})

	It("does not bind the configured port when given a listener", func() {
		taken, err := net.Listen("tcp", "127.0.0.1:0")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(taken.Close)
		_, config.Port, err = net.SplitHostPort(taken.Addr().String())
		Expect(err).NotTo(HaveOccurred())
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(listener.Close)

		_, err = NewServer(config, WithListener(listener))
		Expect(err).NotTo(HaveOccurred())
	})
})

func callLive(addr string) error {
	client := nethttp.Client{Transport: &nethttp.Transport{DisableKeepAlives: true}}
	res, err := client.Get("http://" + addr + "/livez")
	if err != nil {
		return err
	}
	return res.Body.Close()
}
