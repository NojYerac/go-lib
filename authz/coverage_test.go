package authz_test

import (
	. "github.com/nojyerac/go-lib/authz"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Coverage of ServeMux routes", func() {
	verify := func(key, route string) error {
		policies := NewPolicyMap()
		policies.Set(key, RequireAny(testRoleReader))
		return policies.VerifyCoverage(route)
	}

	DescribeTable("accepts an entry written for the route",
		func(key, route string) {
			Expect(verify(key, route)).To(Succeed())
		},
		Entry("literal", "GET /v1/flags", "GET /v1/flags"),
		Entry("method in another case", "get /v1/flags", "GET /v1/flags"),
		Entry("wildcard under another name", "GET /v1/flags/{id}", "GET /v1/flags/{flag}"),
		Entry(":name spelling of a wildcard", "GET /v1/flags/:id", "GET /v1/flags/{id}"),
		Entry("* spelling of a wildcard", "GET /v1/flags/*", "GET /v1/flags/{id}"),
		Entry("multi wildcard", "GET /v1/files/{p...}", "GET /v1/files/{path...}"),
		Entry("{$}", "GET /v1/{$}", "GET /v1/{$}"),
		Entry("subtree", "GET /v1/docs/", "GET /v1/docs/"),
		Entry("route with a host", "GET /v1/flags", "GET example.com/v1/flags"),
		Entry("escaped literal in the route", "GET /v1/a b", "GET /v1/a%20b"),
	)

	DescribeTable("reports a route that the entry only resembles",
		func(key, route string) {
			Expect(verify(key, route)).To(MatchError(ContainSubstring(route)))
		},
		Entry("literal route beside a wildcard", "GET /v1/flags/{id}", "GET /v1/flags/export"),
		Entry("subtree key that lost its slash", HTTPOperation("GET", "/v1/docs/"), "GET /v1/docs/"),
		Entry("literal route beside a subtree key", "GET /v1/docs/", "GET /v1/docs"),
		Entry("exact path of one request on a wildcard route", "GET /v1/flags/me", "GET /v1/flags/{id}"),
		Entry("single wildcard for a multi wildcard", "GET /v1/files/{path}", "GET /v1/files/{path...}"),
		Entry("multi wildcard for a single wildcard", "GET /v1/files/{path...}", "GET /v1/files/{path}"),
		Entry("wildcard for {$}", "GET /v1/{name}", "GET /v1/{$}"),
		Entry("literal and wildcard values mixed", "GET /v1/orgs/acme/{id}", "GET /v1/orgs/{org}/{id}"),
		Entry("another method", "POST /v1/flags", "GET /v1/flags"),
		Entry("key with a query", "GET /v1/flags?all=true", "GET /v1/flags"),
		Entry(":name route, literal to ServeMux", "GET /v1/flags/:id", "GET /v1/flags/:id"),
	)

	It("looks up an operation without a method by its exact key", func() {
		policies := NewPolicyMap()
		policies.Set(GRPCOperation(testGRPCGetFlag), RequireAny(testRoleReader))
		policies.Set("GET /v1/flags", RequireAny(testRoleReader))

		Expect(policies.VerifyCoverage(testGRPCGetFlag)).To(Succeed())
		Expect(policies.Uncovered("/v1/flags", "")).To(Equal([]string{"", "/v1/flags"}))
	})

	It("reports every route of a nil map", func() {
		Expect(PolicyMap(nil).Uncovered("GET /v1/flags")).To(Equal([]string{"GET /v1/flags"}))
	})
})
