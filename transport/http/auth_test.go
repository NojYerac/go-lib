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
