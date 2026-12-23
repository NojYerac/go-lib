package grpc_test

import (
	"context"
	"net"
	"time"

	"github.com/nojyerac/go-lib/auth"
	"github.com/nojyerac/go-lib/authz"
	. "github.com/nojyerac/go-lib/transport/grpc"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	grpchealth "google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/reflection"
	reflectionpb "google.golang.org/grpc/reflection/grpc_reflection_v1"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

const (
	testSubject    = "user-1"
	testRole       = "reader"
	testFullMethod = "/svc.Example/Read"

	testPublicMethod    = "/svc.Example/Public"
	testForgottenMethod = "/svc.Example/Forgotten"
	testReflectionAlpha = "/grpc.reflection.v1alpha.ServerReflection/ServerReflectionInfo"
)

type grpcValidatorStub struct {
	claims *auth.Claims
	err    error
}

func (v *grpcValidatorStub) Validate(context.Context, string) (*auth.Claims, error) {
	if v.err != nil {
		return nil, v.err
	}
	return v.claims, nil
}

type streamStub struct {
	grpc.ServerStream
	ctx context.Context
}

func (s *streamStub) SetHeader(metadata.MD) error {
	return nil
}

func (s *streamStub) SendHeader(metadata.MD) error {
	return nil
}

func (s *streamStub) SetTrailer(metadata.MD) {}

func (s *streamStub) Context() context.Context {
	return s.ctx
}

func (s *streamStub) SendMsg(any) error {
	return nil
}

func (s *streamStub) RecvMsg(any) error {
	return nil
}

var _ = Describe("Auth interceptors", func() {
	var (
		validator *grpcValidatorStub
		policies  authz.PolicyMap
	)

	BeforeEach(func() {
		validator = &grpcValidatorStub{claims: &auth.Claims{Subject: testSubject, Roles: []string{testRole}}}
		policies = authz.NewPolicyMap()
		policies.Set(authz.GRPCOperation(testFullMethod), authz.RequireAny(testRole))
		policies.Set(authz.GRPCOperation(testPublicMethod), authz.Public())
	})

	Describe("AuthServerOptions", func() {
		It("returns unary and stream options", func() {
			options := AuthServerOptions(validator, policies)
			Expect(options).To(HaveLen(2))
		})
	})

	Describe("AuthUnaryServerInterceptor", func() {
		It("returns unauthenticated when token is missing", func() {
			interceptor := AuthUnaryServerInterceptor(validator, policies)

			_, err := interceptor(
				context.Background(),
				nil,
				&grpc.UnaryServerInfo{FullMethod: testFullMethod},
				func(context.Context, any) (any, error) { return nil, nil },
			)

			Expect(status.Code(err)).To(Equal(codes.Unauthenticated))
		})

		It("returns permission denied for insufficient roles", func() {
			validator.claims = &auth.Claims{Subject: testSubject, Roles: []string{"viewer"}}
			interceptor := AuthUnaryServerInterceptor(validator, policies)
			ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("authorization", "Bearer token"))

			_, err := interceptor(
				ctx,
				nil,
				&grpc.UnaryServerInfo{FullMethod: testFullMethod},
				func(context.Context, any) (any, error) { return nil, nil },
			)

			Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		})

		It("injects claims into handler context when authorized", func() {
			interceptor := AuthUnaryServerInterceptor(validator, policies)
			ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("authorization", "Bearer token"))

			_, err := interceptor(
				ctx,
				nil,
				&grpc.UnaryServerInfo{FullMethod: testFullMethod},
				func(handlerCtx context.Context, _ any) (any, error) {
					claims, ok := auth.FromContext(handlerCtx)
					Expect(ok).To(BeTrue())
					Expect(claims.Subject).To(Equal(testSubject))
					return nil, nil
				},
			)

			Expect(err).NotTo(HaveOccurred())
		})
	})

	Describe("AuthStreamServerInterceptor", func() {
		It("injects claims into stream context when authorized", func() {
			interceptor := AuthStreamServerInterceptor(validator, policies)
			ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("authorization", "Bearer token"))
			stream := &streamStub{ctx: ctx}

			err := interceptor(
				nil,
				stream,
				&grpc.StreamServerInfo{FullMethod: testFullMethod},
				func(_ any, wrapped grpc.ServerStream) error {
					claims, ok := auth.FromContext(wrapped.Context())
					Expect(ok).To(BeTrue())
					Expect(claims.Subject).To(Equal(testSubject))
					return nil
				},
			)

			Expect(err).NotTo(HaveOccurred())
		})

		It("returns unauthenticated when metadata is missing", func() {
			interceptor := AuthStreamServerInterceptor(validator, policies)
			stream := &streamStub{ctx: context.Background()}

			err := interceptor(
				nil,
				stream,
				&grpc.StreamServerInfo{FullMethod: testFullMethod},
				func(_ any, _ grpc.ServerStream) error { return nil },
			)

			Expect(status.Code(err)).To(Equal(codes.Unauthenticated))
		})
	})
})

// authUnary and authStream run one call through an interceptor and report the
// context the handler saw, which is nil when the handler did not run.
func authUnary(
	ctx context.Context, v auth.Validator, p authz.PolicyMap, method string,
) (seen context.Context, err error) {
	_, err = AuthUnaryServerInterceptor(v, p)(ctx, nil, &grpc.UnaryServerInfo{FullMethod: method},
		func(handlerCtx context.Context, _ any) (any, error) {
			seen = handlerCtx
			return nil, nil
		})
	return seen, err
}

func authStream(
	ctx context.Context, v auth.Validator, p authz.PolicyMap, method string,
) (seen context.Context, err error) {
	err = AuthStreamServerInterceptor(v, p)(nil, &streamStub{ctx: ctx}, &grpc.StreamServerInfo{FullMethod: method},
		func(_ any, ss grpc.ServerStream) error {
			seen = ss.Context()
			return nil
		})
	return seen, err
}

var _ = Describe("Auth interceptors default-deny", func() {
	type call func(context.Context, auth.Validator, authz.PolicyMap, string) (context.Context, error)

	var (
		validator *grpcValidatorStub
		policies  authz.PolicyMap
		withToken context.Context
	)

	BeforeEach(func() {
		validator = &grpcValidatorStub{claims: &auth.Claims{Subject: testSubject, Roles: []string{testRole}}}
		policies = authz.NewPolicyMap()
		policies.Set(authz.GRPCOperation(testPublicMethod), authz.Public())
		withToken = metadata.NewIncomingContext(context.Background(), metadata.Pairs("authorization", "Bearer token"))
	})

	for name, invoke := range map[string]call{"unary": authUnary, "stream": authStream} {
		Describe(name, func() {
			It("refuses a method with no policy without a token", func() {
				seen, err := invoke(context.Background(), validator, policies, testForgottenMethod)
				Expect(status.Code(err)).To(Equal(codes.Unauthenticated))
				Expect(seen).To(BeNil())
			})

			It("refuses a method with no policy with a valid token", func() {
				seen, err := invoke(withToken, validator, policies, testForgottenMethod)
				Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
				Expect(seen).To(BeNil())
			})

			It("refuses every method when the policy map is nil", func() {
				seen, err := invoke(withToken, validator, nil, testForgottenMethod)
				Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
				Expect(seen).To(BeNil())
			})

			It("runs a Public() method without a token", func() {
				validator.err = auth.ErrInvalidToken
				seen, err := invoke(context.Background(), validator, policies, testPublicMethod)
				Expect(err).NotTo(HaveOccurred())
				Expect(seen).NotTo(BeNil())
			})

			DescribeTable("runs a standard health or reflection method that has no policy",
				func(method string) {
					seen, err := invoke(context.Background(), validator, policies, method)
					Expect(err).NotTo(HaveOccurred())
					Expect(seen).NotTo(BeNil())
				},
				Entry("health check", healthpb.Health_Check_FullMethodName),
				Entry("health watch", healthpb.Health_Watch_FullMethodName),
				Entry("health list", healthpb.Health_List_FullMethodName),
				Entry("reflection v1", reflectionpb.ServerReflection_ServerReflectionInfo_FullMethodName),
				Entry("reflection v1alpha", testReflectionAlpha),
			)

			It("enforces a policy set on a health method", func() {
				policies.Set(healthpb.Health_Check_FullMethodName, authz.RequireAny("admin"))
				seen, err := invoke(withToken, validator, policies, healthpb.Health_Check_FullMethodName)
				Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
				Expect(seen).To(BeNil())
			})
		})
	}
})

var _ = Describe("Auth interceptors on a server with health and reflection", func() {
	var conn *grpc.ClientConn

	BeforeEach(func() {
		listener := bufconn.Listen(1024 * 1024)
		server := NewServer(func(s *grpc.Server) {
			healthpb.RegisterHealthServer(s, grpchealth.NewServer())
			reflection.Register(s)
		}, AuthServerOptions(&grpcValidatorStub{err: auth.ErrInvalidToken}, authz.NewPolicyMap())...)
		go func() {
			defer GinkgoRecover()
			Expect(server.Serve(listener)).To(Succeed())
		}()
		DeferCleanup(server.Stop)

		var err error
		conn, err = grpc.NewClient("passthrough:///bufnet",
			grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
				return listener.DialContext(ctx)
			}),
		)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(conn.Close)
	})

	It("answers a health check without a token", func(ctx SpecContext) {
		res, err := healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.GetStatus()).To(Equal(healthpb.HealthCheckResponse_SERVING))
	}, SpecTimeout(5*time.Second))

	It("lists services over reflection without a token", func(ctx SpecContext) {
		stream, err := reflectionpb.NewServerReflectionClient(conn).ServerReflectionInfo(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(stream.Send(&reflectionpb.ServerReflectionRequest{
			MessageRequest: &reflectionpb.ServerReflectionRequest_ListServices{},
		})).To(Succeed())
		res, err := stream.Recv()
		Expect(err).NotTo(HaveOccurred())
		Expect(res.GetListServicesResponse().GetService()).NotTo(BeEmpty())
		Expect(stream.CloseSend()).To(Succeed())
	}, SpecTimeout(5*time.Second))
})
