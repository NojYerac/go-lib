package http_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"

	"github.com/nojyerac/go-lib/auth"
	"github.com/nojyerac/go-lib/authz"
	"github.com/nojyerac/go-lib/health"
	"github.com/nojyerac/go-lib/log"
	. "github.com/nojyerac/go-lib/transport/http"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	testSubject = "user-1"
	testRole    = "reader"
)

type validatorStub struct {
	claims *auth.Claims
	err    error
}

func (v *validatorStub) Validate(context.Context, string) (*auth.Claims, error) {
	if v.err != nil {
		return nil, v.err
	}
	return v.claims, nil
}

var _ = Describe("Auth middleware", func() {
	var (
		s       Server
		stubVal *validatorStub
	)

	doRequest := func(req *http.Request) (int, string) {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}

	BeforeEach(func() {
		stubVal = &validatorStub{claims: &auth.Claims{Subject: testSubject, Roles: []string{testRole}}}
		policies := authz.NewPolicyMap()
		policies.Set(authz.HTTPOperation(http.MethodGet, "/api/protected"), authz.RequireAny(testRole))
		policies.Set(authz.HTTPOperation(http.MethodGet, "/api/public"), authz.Public())

		s = NewServer(
			&Configuration{},
			WithAuthMiddleware(stubVal, policies),
			WithLogger(log.NewLogger(log.TestConfig)),
		)
		s.HandleFunc("GET /forgotten", func(http.ResponseWriter, *http.Request) {
			defer GinkgoRecover()
			Fail("handler of a route with no policy ran")
		})
		s.HandleFunc("GET /public", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("public"))
		})
		s.HandleFunc("GET /protected", func(w http.ResponseWriter, r *http.Request) {
			claims, ok := auth.FromContext(r.Context())
			if !ok {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(claims.Subject))
		})
	})

	It("allows Public() routes without auth header", func() {
		code, body := doRequest(httptest.NewRequest(http.MethodGet, "/api/public", http.NoBody))
		Expect(code).To(Equal(http.StatusOK))
		Expect(body).To(Equal("public"))
	})

	It("does not validate a token sent to a Public() route", func() {
		stubVal.err = auth.ErrInvalidToken
		req := httptest.NewRequest(http.MethodGet, "/api/public", http.NoBody)
		req.Header.Set("Authorization", "Bearer mock-token")
		code, body := doRequest(req)

		Expect(code).To(Equal(http.StatusOK))
		Expect(body).To(Equal("public"))
	})

	DescribeTable("refuses a route that has no policy",
		func(authorization string, validatorErr error, wantCode int) {
			stubVal.err = validatorErr
			req := httptest.NewRequest(http.MethodGet, "/api/forgotten", http.NoBody)
			if authorization != "" {
				req.Header.Set("Authorization", authorization)
			}
			code, body := doRequest(req)

			Expect(code).To(Equal(wantCode))
			Expect(body).To(Equal(http.StatusText(wantCode)))
		},
		Entry("without a token", "", nil, http.StatusUnauthorized),
		Entry("with an invalid token", "Bearer mock-token", auth.ErrInvalidToken, http.StatusUnauthorized),
		Entry("with a valid token", "Bearer mock-token", nil, http.StatusForbidden),
	)

	It("needs a HEAD policy for HEAD requests served by a GET pattern", func() {
		code, _ := doRequest(httptest.NewRequest(http.MethodHead, "/api/protected", http.NoBody))
		Expect(code).To(Equal(http.StatusUnauthorized))
	})

	It("returns 401 when protected route is missing token", func() {
		code, body := doRequest(httptest.NewRequest(http.MethodGet, "/api/protected", http.NoBody))
		Expect(code).To(Equal(http.StatusUnauthorized))
		Expect(body).To(Equal("Unauthorized"))
	})

	It("returns 401 when validator fails token", func() {
		stubVal.err = auth.ErrInvalidToken
		req := httptest.NewRequest(http.MethodGet, "/api/protected", http.NoBody)
		req.Header.Set("Authorization", "Bearer mock-token")
		code, body := doRequest(req)

		Expect(code).To(Equal(http.StatusUnauthorized))
		Expect(body).To(Equal("Unauthorized"))
	})

	It("returns 403 when role requirement fails", func() {
		stubVal.claims = &auth.Claims{Subject: testSubject, Roles: []string{"viewer"}}
		req := httptest.NewRequest(http.MethodGet, "/api/protected", http.NoBody)
		req.Header.Set("Authorization", "Bearer mock-token")
		code, body := doRequest(req)

		Expect(code).To(Equal(http.StatusForbidden))
		Expect(body).To(Equal("Forbidden"))
	})

	It("allows protected route and injects claims when authorized", func() {
		req := httptest.NewRequest(http.MethodGet, "/api/protected", http.NoBody)
		req.Header.Set("Authorization", "Bearer mock-token")
		code, body := doRequest(req)

		Expect(code).To(Equal(http.StatusOK))
		Expect(body).To(Equal(testSubject))
	})

	It("maps unknown validator errors to 401", func() {
		stubVal.err = errors.New("validator unavailable")
		req := httptest.NewRequest(http.MethodGet, "/api/protected", http.NoBody)
		req.Header.Set("Authorization", "Bearer mock-token")
		code, body := doRequest(req)

		Expect(code).To(Equal(http.StatusUnauthorized))
		Expect(body).To(Equal("Unauthorized"))
	})
})

// The policy has to be looked up for the route the mux runs, which splits the
// path before it decodes it.
var _ = Describe("Auth middleware with encoded paths", func() {
	var s Server

	BeforeEach(func() {
		policies := authz.NewPolicyMap()
		policies.Set(authz.HTTPOperation(http.MethodGet, "/api/open"), authz.Public())
		policies.Set(authz.HTTPOperation(http.MethodGet, "/api/items/{id}/status"), authz.Public())
		policies.Set(authz.HTTPOperation(http.MethodGet, "/api/items/{id}"), authz.RequireAny(testRole))
		policies.Set(authz.HTTPOperation(http.MethodGet, "/api/items/known/status"), authz.Public())

		s = NewServer(
			&Configuration{},
			WithAuthMiddleware(&validatorStub{claims: &auth.Claims{Roles: []string{testRole}}}, policies),
			WithLogger(log.NewLogger(log.TestConfig)),
		)
		ok := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }
		s.HandleFunc("GET /items/{id}", ok)
		s.HandleFunc("GET /{name}", ok)
	})

	DescribeTable("does not take another route's Public() policy",
		func(target string) {
			w := httptest.NewRecorder()
			s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, http.NoBody))
			Expect(w.Code).To(Equal(http.StatusUnauthorized))
		},
		Entry("encoded slash", "/api/items/x%2Fstatus"),
		Entry("encoded slash spelling an exact key", "/api/items/known%2Fstatus"),
		Entry("encoded question mark", "/api/open%3Fx"),
		Entry("encoded hash", "/api/open%23x"),
		Entry("encoded trailing space", "/api/open%20"),
	)

	It("applies the route's own policy when a parameter holds an encoded slash", func() {
		req := httptest.NewRequest(http.MethodGet, "/api/items/a%2Fb", http.NoBody)
		req.Header.Set("Authorization", "Bearer mock-token")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		Expect(w.Code).To(Equal(http.StatusOK))
	})
})

type passingChecker struct{ health.Checker }

func (passingChecker) Passed() bool   { return true }
func (passingChecker) String() string { return "ok" }

var _ = Describe("Auth middleware and library endpoints", func() {
	DescribeTable("leaves them reachable without a token or a policy",
		func(target string) {
			s := NewServer(
				&Configuration{},
				WithAuthMiddleware(&validatorStub{err: auth.ErrInvalidToken}, authz.NewPolicyMap()),
				WithLogger(log.NewLogger(log.TestConfig)),
				WithHealthChecker(passingChecker{}),
				WithMetricsHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusOK)
				})),
			)
			w := httptest.NewRecorder()
			s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, http.NoBody))
			Expect(w.Code).To(Equal(http.StatusOK))
		},
		Entry("liveness", "/livez"),
		Entry("version", "/version"),
		Entry("health", "/healthz"),
		Entry("metrics", "/metrics"),
	)
})

// A route takes only the entry written for it, not one whose path happens to
// match the request.
var _ = Describe("Auth middleware and other routes' policies", func() {
	const adminRole = "admin"

	var (
		s       Server
		stubVal *validatorStub
	)

	BeforeEach(func() {
		stubVal = &validatorStub{claims: &auth.Claims{Subject: testSubject, Roles: []string{testRole}}}
		policies := authz.NewPolicyMap()
		policies.Set(authz.HTTPOperation(http.MethodGet, "/api/users/{id}"), authz.Public())
		policies.Set(authz.HTTPOperation(http.MethodGet, "/api/{$}"), authz.Public())
		policies.Set(authz.HTTPOperation(http.MethodGet, "/api/docs"), authz.Public())
		policies.Set("GET /api/docs/", authz.RequireAny(adminRole))
		policies.Set(authz.HTTPOperation(http.MethodGet, "/api/flags/{id}"), authz.RequireAny(testRole))
		policies.Set(authz.HTTPOperation(http.MethodGet, "/api/files/:path"), authz.Public())
		policies.Set("GET /api/static/", authz.Public())
		policies.Set("GET /api/assets/{path...}", authz.Public())
		policies.Set(authz.HTTPOperation(http.MethodGet, "/api/things/open"), authz.Public())
		policies.Set(authz.HTTPOperation(http.MethodGet, "/api/pages/"), authz.Public())
		policies.Set(authz.HTTPOperation(http.MethodGet, "/api/flags/open"), authz.Public())
		policies.Set("GET /api/flags/:id", authz.Public())

		s = NewServer(
			&Configuration{},
			WithAuthMiddleware(stubVal, policies),
			WithLogger(log.NewLogger(log.TestConfig)),
		)
		ok := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }
		for _, pattern := range []string{
			"GET /users/{id}", "GET /users/export",
			"GET /{$}", "GET /secret", "GET /{name}",
			"GET /docs", "GET /docs/",
			"GET /flags/{id}", "GET /flags/export",
			"GET /files/{path...}",
			"GET /static/", "GET /assets/{path...}",
			"GET /things/{id}", "GET /pages/",
		} {
			s.HandleFunc(pattern, ok)
		}
	})

	get := func(target, authorization string) int {
		req := httptest.NewRequest(http.MethodGet, target, http.NoBody)
		if authorization != "" {
			req.Header.Set("Authorization", authorization)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		return w.Code
	}

	DescribeTable("refuses a route that only resembles another route's entry",
		func(target string) {
			Expect(get(target, "")).To(Equal(http.StatusUnauthorized))
			Expect(get(target, "Bearer mock-token")).To(Equal(http.StatusForbidden))
		},
		Entry("literal route beside a wildcard Public()", "/api/users/export"),
		Entry("literal route beside a {$} Public()", "/api/secret"),
		Entry("literal route beside a wildcard role entry", "/api/flags/export"),
		Entry("subtree beside a literal Public()", "/api/docs/intro"),
		Entry("multi wildcard beside a single wildcard", "/api/files/a"),
		Entry("subtree whose entry lost its slash in HTTPOperation", "/api/pages/a"),
		Entry("wildcard route sent the text of a {$} key", "/api/%7B$%7D"),
	)

	It("prefers a role requirement between two spellings of a route", func() {
		Expect(get("/api/flags/42", "")).To(Equal(http.StatusUnauthorized))
		Expect(get("/api/flags/42", "Bearer mock-token")).To(Equal(http.StatusOK))
	})

	It("keeps a subtree's role entry over a literal Public() entry", func() {
		Expect(get("/api/docs/", "")).To(Equal(http.StatusUnauthorized))
		Expect(get("/api/docs/", "Bearer mock-token")).To(Equal(http.StatusForbidden))
		stubVal.claims.Roles = []string{adminRole}
		Expect(get("/api/docs/", "Bearer mock-token")).To(Equal(http.StatusOK))
	})

	DescribeTable("applies the route's own entry",
		func(target string) {
			Expect(get(target, "")).To(Equal(http.StatusOK))
		},
		Entry("wildcard", "/api/users/42"),
		Entry("{$}", "/api/"),
		Entry("literal beside a subtree", "/api/docs"),
		Entry("subtree", "/api/static/css/site.css"),
		Entry("multi wildcard", "/api/assets/img/logo.png"),
		Entry("exact path on a wildcard route", "/api/things/open"),
		Entry("exact path over the pattern's role entry", "/api/flags/open"),
	)
})
