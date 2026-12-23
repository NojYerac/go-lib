package http

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/nojyerac/go-lib/auth"
	"github.com/nojyerac/go-lib/authz"
)

// WithAuthMiddleware authenticates and authorizes every route added with Handle
// or HandleFunc. A route with no policy is refused: 401 without a valid token,
// 403 with one. Only a route whose policy is authz.Public() runs without a token.
// The server's own utility endpoints do not pass through the middleware.
func WithAuthMiddleware(validator auth.Validator, policies authz.PolicyMap) Option {
	return WithMiddleware(authMiddleware(validator, policies))
}

func authMiddleware(validator auth.Validator, policies authz.PolicyMap) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			operation := authz.HTTPOperation(r.Method, routedPath(r.URL))
			if requirement, ok := policies.Requirement(operation); ok && requirement.IsPublic() {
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

			if err := policies.Authorize(claims, operation); err != nil {
				writeAuthError(w, err)
				return
			}

			ctx := auth.WithClaims(r.Context(), claims)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// routedPath returns the path to look up a policy for, split into segments the
// way ServeMux splits it. A segment stays encoded if decoding it would add a
// "/", "?", "#" or outer space: the policy lookup would read those as structure
// and could apply another route's policy, including its Public() marker.
func routedPath(u *url.URL) string {
	segments := strings.Split(u.EscapedPath(), "/")
	for i, segment := range segments {
		decoded, err := url.PathUnescape(segment)
		if err != nil || strings.ContainsAny(decoded, "/?#") || strings.TrimSpace(decoded) != decoded {
			continue
		}
		segments[i] = decoded
	}
	return strings.Join(segments, "/")
}

func writeAuthError(w http.ResponseWriter, err error) {
	status := auth.HTTPStatus(err)
	w.WriteHeader(status)
	//nolint:gosec // G705: writing standard HTTP status text, not user input
	_, _ = w.Write([]byte(http.StatusText(status)))
}
