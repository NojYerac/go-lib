package grpc_test

import (
	"context"
	"encoding/json"
	"net"
	"strings"

	"github.com/nojyerac/go-lib/auth"
	"github.com/nojyerac/go-lib/authz"
	. "github.com/nojyerac/go-lib/transport/grpc"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	pb "google.golang.org/grpc/examples/features/proto/echo"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

const (
	unaryEchoMethod  = "/grpc.examples.echo.Echo/UnaryEcho"
	streamEchoMethod = "/grpc.examples.echo.Echo/BidirectionalStreamingEcho"

	panicClientMessage = "internal error"
	panicLogMessage    = "recovered from panic in gRPC server"
)

type panickingValidator struct{}

func (panickingValidator) Validate(context.Context, string) (*auth.Claims, error) {
	panic(errMock)
}

func panickingAuthOptions() []grpc.ServerOption {
	policies := authz.NewPolicyMap()
	policies.Set(authz.GRPCOperation(unaryEchoMethod), authz.RequireAny("reader"))
	policies.Set(authz.GRPCOperation(streamEchoMethod), authz.RequireAny("reader"))
	return AuthServerOptions(panickingValidator{}, policies)
}

// startEcho serves an echo server built by NewServer with opts and returns a
// client for it.
func startEcho(opts ...grpc.ServerOption) pb.EchoClient {
	listener := bufconn.Listen(bufSz)
	srv := NewServer(func(s *grpc.Server) {
		pb.RegisterEchoServer(s, &server{})
	}, opts...)
	go func() {
		defer GinkgoRecover()
		Expect(srv.Serve(listener)).To(Succeed())
	}()
	DeferCleanup(srv.Stop)
	conn, err := grpc.NewClient(
		"passthrough:///bufconn",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
			return listener.Dial()
		}),
	)
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(conn.Close)
	return pb.NewEchoClient(conn)
}

func expectRecovered(err error) {
	GinkgoHelper()
	Expect(status.Code(err)).To(Equal(codes.Internal))
	Expect(status.Convert(err).Message()).To(Equal(panicClientMessage))
}

// expectPanicLogged checks that exactly one log entry carries the panic value,
// and that it is the recovery handler's entry with the panicking stack. It
// returns that entry.
func expectPanicLogged(method, stackFile string) map[string]any {
	GinkgoHelper()
	var entries []map[string]any
	for _, line := range strings.Split(b.String(), "\n") {
		if !strings.Contains(line, errMock.Error()) {
			continue
		}
		entry := map[string]any{}
		Expect(json.Unmarshal([]byte(line), &entry)).To(Succeed())
		entries = append(entries, entry)
	}
	Expect(entries).To(HaveLen(1))
	Expect(entries[0]).To(SatisfyAll(
		HaveKeyWithValue("level", "error"),
		HaveKeyWithValue("msg", panicLogMessage),
		HaveKeyWithValue("panic", errMock.Error()),
		HaveKeyWithValue("grpc.method", method),
		HaveKeyWithValue("stack", ContainSubstring(stackFile)),
	))
	return entries[0]
}

func callUnary(ctx context.Context, c pb.EchoClient, msg string) error {
	_, err := c.UnaryEcho(ctx, &pb.EchoRequest{Message: msg})
	return err
}

func callStream(ctx context.Context, c pb.EchoClient, msg string) error {
	GinkgoHelper()
	stream, err := c.BidirectionalStreamingEcho(ctx)
	Expect(err).NotTo(HaveOccurred())
	// Send may report EOF if the server has already ended the stream.
	_ = stream.Send(&pb.EchoRequest{Message: msg})
	_, err = stream.Recv()
	return err
}

var _ = Describe("panic recovery around caller interceptors", func() {
	var ctx context.Context

	BeforeEach(func() {
		ctx = metadata.AppendToOutgoingContext(context.Background(), "authorization", "Bearer token")
		b.Reset()
	})

	It("recovers a panic in a chained unary interceptor", func() {
		c := startEcho(grpc.ChainUnaryInterceptor(
			func(context.Context, any, *grpc.UnaryServerInfo, grpc.UnaryHandler) (any, error) {
				panic(errMock)
			},
		))
		expectRecovered(callUnary(ctx, c, testEchoMessage))
		expectPanicLogged(unaryEchoMethod, "recovery_test.go")
	})

	It("recovers a panic in a chained stream interceptor", func() {
		c := startEcho(grpc.ChainStreamInterceptor(
			func(any, grpc.ServerStream, *grpc.StreamServerInfo, grpc.StreamHandler) error {
				panic(errMock)
			},
		))
		expectRecovered(callStream(ctx, c, testEchoMessage))
		expectPanicLogged(streamEchoMethod, "recovery_test.go")
	})

	It("recovers a panic in the unary auth interceptor", func() {
		c := startEcho(panickingAuthOptions()...)
		expectRecovered(callUnary(ctx, c, testEchoMessage))
		expectPanicLogged(unaryEchoMethod, "recovery_test.go")
	})

	It("recovers a panic in the stream auth interceptor", func() {
		c := startEcho(panickingAuthOptions()...)
		expectRecovered(callStream(ctx, c, testEchoMessage))
		expectPanicLogged(streamEchoMethod, "recovery_test.go")
	})

	It("returns a unary handler panic to caller interceptors as an error", func() {
		seen := make(chan error, 1)
		c := startEcho(grpc.ChainUnaryInterceptor(
			func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
				res, err := h(ctx, req)
				seen <- err
				return res, err
			},
		))
		expectRecovered(callUnary(ctx, c, triggerPanic))
		var err error
		Expect(seen).To(Receive(&err))
		expectRecovered(err)
		expectPanicLogged(unaryEchoMethod, "grpc_test.go")
	})

	It("returns a stream handler panic to caller interceptors as an error", func() {
		seen := make(chan error, 1)
		c := startEcho(grpc.ChainStreamInterceptor(
			func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, h grpc.StreamHandler) error {
				err := h(srv, ss)
				seen <- err
				return err
			},
		))
		expectRecovered(callStream(ctx, c, triggerPanic))
		var err error
		Expect(seen).To(Receive(&err))
		expectRecovered(err)
		expectPanicLogged(streamEchoMethod, "grpc_test.go")
	})
})
