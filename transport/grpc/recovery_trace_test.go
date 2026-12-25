package grpc_test

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
	"google.golang.org/grpc"
	pb "google.golang.org/grpc/examples/features/proto/echo"
)

type echoCall func(context.Context, pb.EchoClient, string) error

// useTracerProvider must run before startEcho: the server's stats handler takes
// the global provider when it is built.
func useTracerProvider(tp trace.TracerProvider) {
	otel.SetTracerProvider(tp)
	DeferCleanup(otel.SetTracerProvider, noop.NewTracerProvider())
}

// spanSpy returns server options that send the span context of each call to
// seen. A request for panicInInterceptor makes the interceptor itself panic.
func spanSpy(seen chan<- trace.SpanContext, panicInInterceptor bool) []grpc.ServerOption {
	record := func(ctx context.Context) {
		seen <- trace.SpanContextFromContext(ctx)
		if panicInInterceptor {
			panic(errMock)
		}
	}
	return []grpc.ServerOption{
		grpc.ChainUnaryInterceptor(
			func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
				record(ctx)
				return h(ctx, req)
			},
		),
		grpc.ChainStreamInterceptor(
			func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, h grpc.StreamHandler) error {
				record(ss.Context())
				return h(srv, ss)
			},
		),
	}
}

var _ = Describe("panic log trace correlation", func() {
	BeforeEach(func() {
		b.Reset()
	})

	DescribeTable("adds the IDs of the request span",
		func(call echoCall, method, stackFile string, panicInInterceptor bool) {
			tp := sdktrace.NewTracerProvider()
			DeferCleanup(tp.Shutdown, context.Background())
			useTracerProvider(tp)
			seen := make(chan trace.SpanContext, 1)
			c := startEcho(spanSpy(seen, panicInInterceptor)...)

			expectRecovered(call(context.Background(), c, triggerPanic))

			var sc trace.SpanContext
			Expect(seen).To(Receive(&sc))
			Expect(sc.IsValid()).To(BeTrue())
			Expect(expectPanicLogged(method, stackFile)).To(SatisfyAll(
				HaveKeyWithValue("traceID", sc.TraceID().String()),
				HaveKeyWithValue("spanID", sc.SpanID().String()),
			))
		},
		Entry("unary handler", echoCall(callUnary), unaryEchoMethod, "grpc_test.go", false),
		Entry("stream handler", echoCall(callStream), streamEchoMethod, "grpc_test.go", false),
		Entry("unary interceptor", echoCall(callUnary), unaryEchoMethod, "recovery_trace_test.go", true),
		Entry("stream interceptor", echoCall(callStream), streamEchoMethod, "recovery_trace_test.go", true),
	)

	DescribeTable("omits the IDs without a valid span",
		func(call echoCall, method string) {
			useTracerProvider(noop.NewTracerProvider())
			c := startEcho()

			expectRecovered(call(context.Background(), c, triggerPanic))

			Expect(expectPanicLogged(method, "grpc_test.go")).To(SatisfyAll(
				Not(HaveKey("traceID")),
				Not(HaveKey("spanID")),
			))
		},
		Entry("unary", echoCall(callUnary), unaryEchoMethod),
		Entry("stream", echoCall(callStream), streamEchoMethod),
	)
})
