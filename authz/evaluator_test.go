package authz_test

import (
	. "github.com/nojyerac/go-lib/auth"
	. "github.com/nojyerac/go-lib/authz"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	testRoleAdmin  = "admin"
	testRoleWriter = "writer"
	testRoleReader = "reader"
)

var _ = Describe("Evaluator", func() {
	Describe("RequireAny", func() {
		It("normalizes empty and duplicate roles", func() {
			req := RequireAny("", testRoleReader, testRoleReader, testRoleAdmin)

			Expect(req.AnyOf).To(Equal([]string{testRoleReader, testRoleAdmin}))
			Expect(req.AllOf).To(BeNil())
		})
	})

	Describe("RequireAll", func() {
		It("normalizes empty and duplicate roles", func() {
			req := RequireAll("", testRoleReader, testRoleReader, testRoleAdmin)

			Expect(req.AllOf).To(Equal([]string{testRoleReader, testRoleAdmin}))
			Expect(req.AnyOf).To(BeNil())
		})
	})

	Describe("IsEmpty", func() {
		It("returns true when no requirements are provided", func() {
			Expect(Requirement{}.IsEmpty()).To(BeTrue())
		})

		It("returns false when any requirement exists", func() {
			Expect(Requirement{AnyOf: []string{testRoleReader}}.IsEmpty()).To(BeFalse())
			Expect(Requirement{AllOf: []string{testRoleAdmin}}.IsEmpty()).To(BeFalse())
		})
	})

	Describe("SatisfiedBy", func() {
		It("allows empty requirement", func() {
			Expect(Requirement{}.SatisfiedBy(nil)).To(BeTrue())
		})

		It("denies non-empty requirement for nil claims", func() {
			Expect(RequireAny(testRoleReader).SatisfiedBy(nil)).To(BeFalse())
		})

		It("requires all roles in AllOf", func() {
			claims := &Claims{Roles: []string{testRoleReader, testRoleAdmin}}

			Expect(RequireAll(testRoleReader, testRoleAdmin).SatisfiedBy(claims)).To(BeTrue())
			Expect(RequireAll(testRoleReader, "owner").SatisfiedBy(claims)).To(BeFalse())
		})

		It("requires at least one role in AnyOf", func() {
			claims := &Claims{Roles: []string{testRoleReader, testRoleAdmin}}

			Expect(RequireAny("owner", testRoleAdmin).SatisfiedBy(claims)).To(BeTrue())
			Expect(RequireAny("owner", testRoleWriter).SatisfiedBy(claims)).To(BeFalse())
		})

		It("supports combined AnyOf and AllOf requirements", func() {
			claims := &Claims{Roles: []string{testRoleReader, testRoleAdmin}}

			req := Requirement{AllOf: []string{testRoleReader}, AnyOf: []string{testRoleWriter, testRoleAdmin}}
			Expect(req.SatisfiedBy(claims)).To(BeTrue())

			req = Requirement{AllOf: []string{testRoleReader}, AnyOf: []string{testRoleWriter, "owner"}}
			Expect(req.SatisfiedBy(claims)).To(BeFalse())
		})
	})

	Describe("Authorize", func() {
		It("returns nil when requirement is satisfied", func() {
			claims := &Claims{Roles: []string{testRoleReader}}
			Expect(Authorize(claims, RequireAny(testRoleReader))).To(Succeed())
		})

		It("returns permission denied when requirement is not satisfied", func() {
			claims := &Claims{Roles: []string{testRoleReader}}
			Expect(Authorize(claims, RequireAll(testRoleAdmin))).To(MatchError(ErrPermissionDenied))
		})
	})
})
