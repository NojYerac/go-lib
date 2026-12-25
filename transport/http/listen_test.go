package http_test

import (
	"io"
	"net"
	"time"

	"github.com/nojyerac/go-lib/log"
	. "github.com/nojyerac/go-lib/transport/http"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("read header timeout", func() {
	newServer := func(opts ...Option) Server {
		return NewServer(&Configuration{}, append(opts, WithLogger(log.Nop()))...)
	}

	freeAddr := func() (net.Listener, string) {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		Expect(err).NotTo(HaveOccurred())
		return l, l.Addr().String()
	}

	// expectClosed sends half a request and waits for the server to hang up.
	expectClosed := func(addr string) {
		var conn net.Conn
		Eventually(func() (err error) {
			conn, err = net.Dial("tcp", addr)
			return err
		}).Should(Succeed())
		DeferCleanup(conn.Close)
		_, err := conn.Write([]byte("GET /livez HTTP/1.1\r\n"))
		Expect(err).NotTo(HaveOccurred())
		Expect(conn.SetReadDeadline(time.Now().Add(3 * time.Second))).To(Succeed())
		_, err = io.ReadAll(conn)
		Expect(err).NotTo(HaveOccurred(), "the server should close the connection")
	}

	It("applies to Listen", func() {
		s := newServer(WithReadHeaderTimeout(200 * time.Millisecond))
		l, addr := freeAddr()
		DeferCleanup(l.Close)
		go func() { _ = s.Listen(l) }()
		expectClosed(addr)
	})

	It("applies to ListenAndServe", func() {
		s := newServer(WithReadHeaderTimeout(200 * time.Millisecond))
		l, addr := freeAddr()
		Expect(l.Close()).To(Succeed())
		// ListenAndServe cannot be stopped; it lasts as long as the suite.
		go func() { _ = s.ListenAndServe(addr) }()
		expectClosed(addr)
	})

	DescribeTable("is 10 seconds unless a positive duration is given",
		func(opts ...Option) {
			Expect(ReadHeaderTimeout(newServer(opts...))).To(Equal(10 * time.Second))
		},
		Entry("no option"),
		Entry("zero", WithReadHeaderTimeout(0)),
		Entry("negative", WithReadHeaderTimeout(-time.Second)),
	)
})
