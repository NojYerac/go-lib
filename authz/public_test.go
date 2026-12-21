package authz_test

import (
	. "github.com/nojyerac/go-lib/auth"
	. "github.com/nojyerac/go-lib/authz"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const testGRPCGetFlag = "/flag.v1.FlagService/GetFlag"

var _ = Describe("Default-deny policy", func() {
	var policies PolicyMap

	BeforeEach(func() {
		policies = NewPolicyMap()
		policies.Set(HTTPOperation("GET", "/v1/flags"), RequireAny(testRoleReader, testRoleAdmin))
		policies.Set(HTTPOperation("GET", "/v1/health"), Public())
	})

	Describe("Public", func() {
		It("is marked public and is not empty", func() {
			Expect(Public().IsPublic()).To(BeTrue())
			Expect(Public().IsEmpty()).To(BeFalse())
			Expect(Requirement{}.IsPublic()).To(BeFalse())
		})

		It("is satisfied without claims", func() {
			Expect(Public().SatisfiedBy(nil)).To(BeTrue())
			Expect(Authorize(nil, Public())).To(Succeed())
		})
	})

	Describe("PolicyMap.Authorize", func() {
		It("denies an unmatched route", func() {
			claims := &Claims{Subject: "u", Roles: []string{testRoleAdmin}}
			Expect(policies.Authorize(claims, HTTPOperation("DELETE", "/v1/flags/1"))).To(MatchError(ErrPermissionDenied))
		})

		It("denies an unmatched route for nil claims and an empty policy map", func() {
			Expect(NewPolicyMap().Authorize(nil, HTTPOperation("GET", "/v1/anything"))).To(MatchError(ErrPermissionDenied))
			Expect(PolicyMap(nil).Authorize(nil, HTTPOperation("GET", "/v1/anything"))).To(MatchError(ErrPermissionDenied))
		})

		It("allows a Public route without claims", func() {
			Expect(policies.Authorize(nil, HTTPOperation("GET", "/v1/health"))).To(Succeed())
		})

		It("still enforces roles on a protected route", func() {
			Expect(policies.Authorize(nil, HTTPOperation("GET", "/v1/flags"))).To(MatchError(ErrPermissionDenied))
			Expect(policies.Authorize(&Claims{Roles: []string{testRoleReader}}, HTTPOperation("GET", "/v1/flags"))).To(Succeed())
		})
	})

	Describe("PolicyMap.Uncovered and VerifyCoverage", func() {
		It("reports no gaps when every route has a policy or Public", func() {
			routes := []string{HTTPOperation("GET", "/v1/flags"), HTTPOperation("GET", "/v1/health")}
			Expect(policies.Uncovered(routes...)).To(BeEmpty())
			Expect(policies.VerifyCoverage(routes...)).To(Succeed())
		})

		It("lists routes with neither a policy nor Public, sorted and deduplicated", func() {
			routes := []string{
				HTTPOperation("POST", "/v1/flags"),
				HTTPOperation("GET", "/v1/flags"),
				HTTPOperation("POST", "/v1/flags"),
				testGRPCGetFlag,
			}
			gaps := policies.Uncovered(routes...)
			Expect(gaps).To(Equal([]string{testGRPCGetFlag, "POST /v1/flags"}))

			err := policies.VerifyCoverage(routes...)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("POST /v1/flags"))
			Expect(err.Error()).To(ContainSubstring(testGRPCGetFlag))
		})
	})
})
