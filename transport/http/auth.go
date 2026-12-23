package http

import (
	"net/http"
	"sync"

	"github.com/nojyerac/go-lib/auth"
	"github.com/nojyerac/go-lib/authz"
	"github.com/nojyerac/go-lib/internal/httproute"
)

// WithAuthMiddleware authenticates and authorizes every route added with Handle
// or HandleFunc. A route with no policy is refused: 401 without a valid token,
// 403 with one. Only a route whose policy is authz.Public() runs without a token.
// A policy is a route's own if its path is the route's pattern or the request's
// exact path. The server's own utility endpoints do not pass through the
// middleware.
//
// The policy keys are read once, when the first request is served, so fill the
// map before serving.
func WithAuthMiddleware(validator auth.Validator, policies authz.PolicyMap) Option {
	return WithMiddleware(authMiddleware(validator, policies))
}

func authMiddleware(validator auth.Validator, policies authz.PolicyMap) func(http.Handler) http.Handler {
	keys := sync.OnceValue(func() []httproute.Key { return httproute.ParseKeys(policies) })
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requirement, covered := routedRequirement(policies, keys(), r)
			if covered && requirement.IsPublic() {
				next.ServeHTTP(w, r)
				return
			}

			token, err := auth.BearerToken(r.Header.Get("Authorization"))
			if err != nil {
				writeAuthError(w, err)
				return
			}

			claims, err := validator.Validate(r.Context(), token)
			if err != nil {
				writeAuthError(w, err)
				return
			}

			if !covered {
				writeAuthError(w, auth.ErrPermissionDenied)
				return
			}

			if err := authz.Authorize(claims, requirement); err != nil {
				writeAuthError(w, err)
				return
			}

			ctx := auth.WithClaims(r.Context(), claims)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func writeAuthError(w http.ResponseWriter, err error) {
	status := auth.HTTPStatus(err)
	w.WriteHeader(status)
	//nolint:gosec // G705: writing standard HTTP status text, not user input
	_, _ = w.Write([]byte(http.StatusText(status)))
}
