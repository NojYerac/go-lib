package http_test

import (
	"net/http"
	"net/http/httptest"

	"github.com/nojyerac/go-lib/auth"
	"github.com/nojyerac/go-lib/authz"
	"github.com/nojyerac/go-lib/log"
	. "github.com/nojyerac/go-lib/transport/http"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func newAuthServer(policies authz.PolicyMap) Server {
	return NewServer(
		&Configuration{},
		WithAuthMiddleware(&validatorStub{claims: &auth.Claims{Roles: []string{testRole}}}, policies),
		WithLogger(log.NewLogger(log.TestConfig)),
	)
}

func authorizedGet(s Server, target string) int {
	req := httptest.NewRequest(http.MethodGet, target, http.NoBody)
	req.Header.Set("Authorization", "Bearer mock-token")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	return w.Code
}

func okHandler(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }

var _ = Describe("Auth middleware and VerifyCoverage", func() {
	DescribeTable("agree on whether a route has a policy",
		func(key, pattern, route, target string, covered bool) {
			policies := authz.NewPolicyMap()
			policies.Set(key, authz.RequireAny(testRole))
			s := newAuthServer(policies)
			s.HandleFunc(pattern, okHandler)

			if covered {
				Expect(authorizedGet(s, target)).To(Equal(http.StatusOK))
				Expect(policies.VerifyCoverage(route)).To(Succeed())
			} else {
				Expect(authorizedGet(s, target)).To(Equal(http.StatusForbidden))
				Expect(policies.VerifyCoverage(route)).NotTo(Succeed())
			}
		},
		Entry("wildcard", "GET /api/users/{id}", "GET /users/{id}", "GET /api/users/{id}", "/api/users/42", true),
		Entry("literal beside a wildcard",
			"GET /api/users/{id}", "GET /users/export", "GET /api/users/export", "/api/users/export", false),
		Entry("subtree", "GET /api/docs/", "GET /docs/", "GET /api/docs/", "/api/docs/a", true),
		Entry("subtree key without a slash", "GET /api/docs", "GET /docs/", "GET /api/docs/", "/api/docs/a", false),
		Entry("multi wildcard", "GET /api/f/{p...}", "GET /f/{p...}", "GET /api/f/{p...}", "/api/f/a/b", true),
		Entry("single for multi wildcard", "GET /api/f/{p}", "GET /f/{p...}", "GET /api/f/{p...}", "/api/f/a", false),
		Entry("{$}", "GET /api/{$}", "GET /{$}", "GET /api/{$}", "/api/", true),
		Entry(":name route", "GET /api/x/:id", "GET /x/:id", "GET /api/x/:id", "/api/x/:id", false),
	)

	It("reads the policy keys once, when it serves its first request", func() {
		policies := authz.NewPolicyMap()
		s := newAuthServer(policies)
		s.HandleFunc("GET /early", okHandler)
		s.HandleFunc("GET /late", okHandler)

		policies.Set("GET /api/early", authz.RequireAny(testRole))
		Expect(authorizedGet(s, "/api/early")).To(Equal(http.StatusOK))

		policies.Set("GET /api/late", authz.RequireAny(testRole))
		Expect(authorizedGet(s, "/api/late")).To(Equal(http.StatusForbidden))
	})

	It("refuses a route whose entry was deleted after the keys were read", func() {
		policies := authz.NewPolicyMap()
		policies.Set("GET /api/early", authz.RequireAny(testRole))
		s := newAuthServer(policies)
		s.HandleFunc("GET /early", okHandler)
		Expect(authorizedGet(s, "/api/early")).To(Equal(http.StatusOK))

		delete(policies, "GET /api/early")
		Expect(authorizedGet(s, "/api/early")).To(Equal(http.StatusForbidden))
	})
})
