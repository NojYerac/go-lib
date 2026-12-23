package grpc

import (
	"context"

	grpc_middleware "github.com/grpc-ecosystem/go-grpc-middleware/v2"
	"github.com/nojyerac/go-lib/auth"
	"github.com/nojyerac/go-lib/authz"
	"google.golang.org/grpc"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	reflectionpb "google.golang.org/grpc/reflection/grpc_reflection_v1"
	"google.golang.org/grpc/status"
)

// AuthServerOptions returns the unary and stream auth interceptors.
//
// A method with no policy is refused: codes.Unauthenticated without a valid
// token, codes.PermissionDenied with one. Only a method whose policy is
// authz.Public() runs without a token. The standard gRPC health and reflection
// methods are exempt while the map has no policy for them.
func AuthServerOptions(validator auth.Validator, policies authz.PolicyMap) []grpc.ServerOption {
	return []grpc.ServerOption{
		grpc.ChainUnaryInterceptor(AuthUnaryServerInterceptor(validator, policies)),
		grpc.ChainStreamInterceptor(AuthStreamServerInterceptor(validator, policies)),
	}
}

// AuthUnaryServerInterceptor enforces policies on unary calls, as described on
// AuthServerOptions.
func AuthUnaryServerInterceptor(validator auth.Validator, policies authz.PolicyMap) grpc.UnaryServerInterceptor {
	return func(
		ctx context.Context,
		req interface{},
		info *grpc.UnaryServerInfo,
		handler grpc.UnaryHandler,
	) (interface{}, error) {
		ctx, err := authorizeMethod(ctx, validator, policies, info.FullMethod)
		if err != nil {
			return nil, err
		}

		return handler(ctx, req)
	}
}

// AuthStreamServerInterceptor enforces policies on streaming calls, as described
// on AuthServerOptions.
func AuthStreamServerInterceptor(validator auth.Validator, policies authz.PolicyMap) grpc.StreamServerInterceptor {
	return func(
		srv interface{},
		ss grpc.ServerStream,
		info *grpc.StreamServerInfo,
		handler grpc.StreamHandler,
	) error {
		ctx, err := authorizeMethod(ss.Context(), validator, policies, info.FullMethod)
		if err != nil {
			return err
		}

		wrapped := grpc_middleware.WrapServerStream(ss)
		wrapped.WrappedContext = ctx
		return handler(srv, wrapped)
	}
}

// authorizeMethod returns the context to run fullMethod with, which carries the
// caller's claims if a token was required, or a gRPC status error.
func authorizeMethod(
	ctx context.Context,
	validator auth.Validator,
	policies authz.PolicyMap,
	fullMethod string,
) (context.Context, error) {
	operation := authz.GRPCOperation(fullMethod)
	requirement, ok := policies.Requirement(operation)
	if ok && requirement.IsPublic() || !ok && isHealthOrReflection(fullMethod) {
		return ctx, nil
	}

	claims, err := authenticateClaims(ctx, validator)
	if err != nil {
		return nil, grpcAuthError(err)
	}
	if err := policies.Authorize(claims, operation); err != nil {
		return nil, grpcAuthError(err)
	}

	return auth.WithClaims(ctx, claims), nil
}

// isHealthOrReflection reports whether fullMethod belongs to the standard gRPC
// health or reflection services. Callers register these on their own server, and
// probes and tooling call them without a token.
func isHealthOrReflection(fullMethod string) bool {
	switch fullMethod {
	case healthpb.Health_Check_FullMethodName,
		healthpb.Health_List_FullMethodName,
		healthpb.Health_Watch_FullMethodName,
		reflectionpb.ServerReflection_ServerReflectionInfo_FullMethodName,
		"/grpc.reflection.v1alpha.ServerReflection/ServerReflectionInfo":
		return true
	}
	return false
}

func authenticateClaims(ctx context.Context, validator auth.Validator) (*auth.Claims, error) {
	token, err := bearerTokenFromIncomingMetadata(ctx)
	if err != nil {
		return nil, err
	}
	return validator.Validate(ctx, token)
}

func bearerTokenFromIncomingMetadata(ctx context.Context) (string, error) {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return "", auth.ErrMissingToken
	}
	header := md.Get("authorization")
	if len(header) < 1 {
		return "", auth.ErrMissingToken
	}
	return auth.BearerToken(header[0])
}

func grpcAuthError(err error) error {
	return status.Error(auth.GRPCCode(err), err.Error())
}
