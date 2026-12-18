package auth

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/golang-jwt/jwt/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	testSub        = "sub"
	testIss        = "iss"
	testAud        = "aud"
	testJti        = "jti"
	testIat        = "iat"
	testNbf        = "nbf"
	testExp        = "exp"
	testRoleAdmin  = "admin"
	testRoleReader = "reader"
	testRoleWriter = "writer"
	testAudSvcA    = "svc-a"
	testAudSvcB    = "svc-b"
	testRoles      = "roles"
)

var _ = Describe("Validator", func() {
	var (
		now    time.Time
		config *Configuration
	)

	BeforeEach(func() {
		now = time.Date(2026, time.February, 28, 12, 0, 0, 0, time.UTC)
		config = NewConfiguration()
		config.Issuer = "issuer.go-lib"
		config.Audience = "go-lib-auth"
		config.HMACSecret = "top-secret"
		config.ClockSkew = 5 * time.Second
	})

	It("validates a signed token and maps standard claims", func() {
		token := mustSignHMACToken(config.HMACSecret, jwt.MapClaims{
			testSub:   "user-1",
			testIss:   config.Issuer,
			testAud:   []string{config.Audience},
			testRoles: []string{testRoleReader, testRoleAdmin},
			testJti:   "jwt-1",
			testIat:   now.Unix(),
			testNbf:   now.Add(-1 * time.Second).Unix(),
			testExp:   now.Add(2 * time.Minute).Unix(),
		})
		validator := NewValidator(config, WithNow(func() time.Time { return now }))

		claims, err := validator.Validate(context.Background(), token)

		Expect(err).NotTo(HaveOccurred())
		Expect(claims.Subject).To(Equal("user-1"))
		Expect(claims.Issuer).To(Equal(config.Issuer))
		Expect(claims.Audience).To(ContainElement(config.Audience))
		Expect(claims.Roles).To(ContainElements("reader", testRoleAdmin))
		Expect(claims.TokenID).To(Equal("jwt-1"))
		Expect(claims.IssuedAt.Unix()).To(Equal(now.Unix()))
		Expect(claims.ExpiresAt.Unix()).To(Equal(now.Add(2 * time.Minute).Unix()))
	})

	It("supports scalar audience and role claims", func() {
		token := mustSignHMACToken(config.HMACSecret, jwt.MapClaims{
			testSub:   "user-2",
			testIss:   config.Issuer,
			testAud:   config.Audience,
			testRoles: testRoleWriter,
			testExp:   now.Add(time.Minute).Unix(),
		})
		validator := NewValidator(config, WithNow(func() time.Time { return now }))

		claims, err := validator.Validate(context.Background(), token)

		Expect(err).NotTo(HaveOccurred())
		Expect(claims.Audience).To(Equal([]string{config.Audience}))
		Expect(claims.Roles).To(Equal([]string{testRoleWriter}))
	})

	It("returns missing token when token is empty", func() {
		validator := NewValidator(config)

		_, err := validator.Validate(context.Background(), "")

		Expect(err).To(MatchError(ErrMissingToken))
	})

	It("returns invalid token when validator receiver is nil", func() {
		var v *validator
		_, err := v.Validate(context.Background(), "token")
		Expect(err).To(MatchError(ContainSubstring(ErrInvalidToken.Error())))
	})

	It("returns invalid token when config or secret is missing", func() {
		v := &validator{}
		_, err := v.Validate(context.Background(), "token")
		Expect(err).To(MatchError(ContainSubstring(ErrInvalidToken.Error())))

		config.HMACSecret = ""
		validator := NewValidator(config)
		_, err = validator.Validate(context.Background(), "any")
		Expect(err).To(MatchError(ContainSubstring(ErrInvalidToken.Error())))
	})

	It("returns invalid token for wrong signature", func() {
		token := mustSignHMACToken("other-secret", jwt.MapClaims{
			testIss: config.Issuer,
			testAud: config.Audience,
			testExp: now.Add(time.Minute).Unix(),
		})
		validator := NewValidator(config, WithNow(func() time.Time { return now }))

		_, err := validator.Validate(context.Background(), token)

		Expect(err).To(MatchError(ContainSubstring(ErrInvalidToken.Error())))
	})

	It("returns invalid token for wrong issuer", func() {
		token := mustSignHMACToken(config.HMACSecret, jwt.MapClaims{
			testIss: "other-issuer",
			testAud: config.Audience,
			testExp: now.Add(time.Minute).Unix(),
		})
		validator := NewValidator(config, WithNow(func() time.Time { return now }))

		_, err := validator.Validate(context.Background(), token)

		Expect(err).To(MatchError(ContainSubstring(ErrInvalidToken.Error())))
	})

	It("returns invalid token for wrong audience", func() {
		token := mustSignHMACToken(config.HMACSecret, jwt.MapClaims{
			testIss: config.Issuer,
			testAud: "different-audience",
			testExp: now.Add(time.Minute).Unix(),
		})
		validator := NewValidator(config, WithNow(func() time.Time { return now }))

		_, err := validator.Validate(context.Background(), token)

		Expect(err).To(MatchError(ContainSubstring(ErrInvalidToken.Error())))
	})

	It("returns token expired when token is outside skew window", func() {
		token := mustSignHMACToken(config.HMACSecret, jwt.MapClaims{
			testIss: config.Issuer,
			testAud: config.Audience,
			testExp: now.Add(-config.ClockSkew - time.Second).Unix(),
		})
		validator := NewValidator(config, WithNow(func() time.Time { return now }))

		_, err := validator.Validate(context.Background(), token)

		Expect(err).To(MatchError(ErrTokenExpired))
	})

	It("accepts a token inside clock skew", func() {
		token := mustSignHMACToken(config.HMACSecret, jwt.MapClaims{
			testSub: "user-3",
			testIss: config.Issuer,
			testAud: config.Audience,
			testExp: now.Add(-config.ClockSkew + time.Second).Unix(),
		})
		validator := NewValidator(config, WithNow(func() time.Time { return now }))

		claims, err := validator.Validate(context.Background(), token)

		Expect(err).NotTo(HaveOccurred())
		Expect(claims.Subject).To(Equal("user-3"))
	})

	It("returns invalid token for unsupported signing method", func() {
		token := mustSignNoneToken(jwt.MapClaims{
			testIss: config.Issuer,
			testAud: config.Audience,
			testExp: now.Add(time.Minute).Unix(),
		})
		validator := NewValidator(config, WithNow(func() time.Time { return now }))

		_, err := validator.Validate(context.Background(), token)

		Expect(err).To(MatchError(ContainSubstring(ErrInvalidToken.Error())))
	})

	It("covers helper branches for claim conversion and error mapping", func() {
		WithNow(nil)(&validator{nowFn: func() time.Time { return now }})

		claims := claimsFromMap(jwt.MapClaims{
			testSub:   "user-4",
			testIss:   "issuer-4",
			testAud:   []any{testAudSvcA, testAudSvcB},
			testRoles: []any{testRoleAdmin, 1},
			testJti:   "jti-4",
			testExp:   json.Number("500"),
			testIat:   "501",
			testNbf:   502,
		})
		Expect(claims.Subject).To(Equal("user-4"))
		Expect(claims.Audience).To(Equal([]string{testAudSvcA, "svc-b"}))
		Expect(claims.Roles).To(Equal([]string{testRoleAdmin, "1"}))
		Expect(claims.ExpiresAt.Unix()).To(Equal(int64(500)))

		n, ok := numericClaimToUnix(struct{}{})
		Expect(ok).To(BeFalse())
		Expect(n).To(BeZero())

		Expect(claimTime(jwt.MapClaims{testExp: struct{}{}}, testExp).IsZero()).To(BeTrue())
		Expect(claimStringSlice(jwt.MapClaims{testRoles: ""}, testRoles)).To(BeNil())
		Expect(claimStringSlice(jwt.MapClaims{testRoles: 1}, testRoles)).To(BeNil())

		Expect(mapJWTError(nil)).To(Succeed())
		Expect(mapJWTError(jwt.ErrTokenExpired)).To(MatchError(ErrTokenExpired))
		Expect(mapJWTError(errors.New("boom"))).To(MatchError(ContainSubstring(ErrInvalidToken.Error())))
	})
})

func mustSignHMACToken(secret string, claims jwt.MapClaims) string {
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signedToken, err := token.SignedString([]byte(secret))
	if err != nil {
		panic(err)
	}
	return signedToken
}

func mustSignNoneToken(claims jwt.MapClaims) string {
	token := jwt.NewWithClaims(jwt.SigningMethodNone, claims)
	signedToken, err := token.SignedString(jwt.UnsafeAllowNoneSignatureType)
	if err != nil {
		panic(err)
	}
	return signedToken
}
