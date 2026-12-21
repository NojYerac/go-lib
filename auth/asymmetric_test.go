package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/golang-jwt/jwt/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	jwksIssuer   = "issuer.jwks"
	jwksAudience = "jwks-audience"
	jwksSubject  = "jwks-user"
	jwksKidA     = "kid-a"
	jwksKidB     = "kid-b"
	jwksKidEd    = "kid-ed"
	jwksKidRSA   = "kid-rsa"
)

// mergeJWKS combines several JWKS documents into one.
func mergeJWKS(docs ...[]byte) []byte {
	var merged jwksDocument
	for _, d := range docs {
		var doc jwksDocument
		Expect(json.Unmarshal(d, &doc)).To(Succeed())
		merged.Keys = append(merged.Keys, doc.Keys...)
	}
	out, err := json.Marshal(merged)
	Expect(err).NotTo(HaveOccurred())
	return out
}

var _ = Describe("Asymmetric validator", func() {
	var (
		priv    *ecdsa.PrivateKey
		signer  *Signer
		now     time.Time
		config  *Configuration
		hits    atomic.Int32
		mu      sync.Mutex
		jwksDoc []byte
		srv     *httptest.Server
	)

	publish := func(doc []byte) {
		mu.Lock()
		defer mu.Unlock()
		jwksDoc = doc
	}

	clock := func() time.Time { return now }

	newValidator := func() Validator {
		return NewValidator(config, WithNow(clock))
	}

	validClaims := func() jwt.MapClaims {
		return jwt.MapClaims{
			testSub: jwksSubject,
			testIss: config.Issuer,
			testAud: []string{config.Audience},
			testIat: now.Unix(),
			testExp: now.Add(5 * time.Minute).Unix(),
		}
	}

	signAndValidate := func(v Validator, s *Signer, claims jwt.MapClaims) (*Claims, error) {
		tok, err := s.Sign(claims)
		Expect(err).NotTo(HaveOccurred())
		return v.Validate(context.Background(), tok)
	}

	BeforeEach(func() {
		var err error
		priv, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		Expect(err).NotTo(HaveOccurred())
		signer, err = NewSigner(jwksKidA, priv)
		Expect(err).NotTo(HaveOccurred())
		now = time.Date(2026, time.December, 21, 12, 0, 0, 0, time.UTC)

		doc, err := signer.JWKS()
		Expect(err).NotTo(HaveOccurred())
		publish(doc)
		hits.Store(0)

		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			mu.Lock()
			body := jwksDoc
			mu.Unlock()
			w.Header().Set("Cache-Control", "public, max-age=3600")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(body)
		}))
		DeferCleanup(srv.Close)

		config = NewJWKSConfiguration()
		config.Issuer = jwksIssuer
		config.Audience = jwksAudience
		config.JWKSURL = srv.URL
		config.MaxTokenLifetime = 10 * time.Minute
	})

	Describe("configuration", func() {
		It("defaults clock skew to 60s in asymmetric mode", func() {
			Expect(NewJWKSConfiguration().ClockSkew).To(Equal(60 * time.Second))
			Expect(NewConfiguration().ClockSkew).To(Equal(30 * time.Second))
		})
	})

	Describe("signer", func() {
		It("rejects keys that are not P-256", func() {
			p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
			Expect(err).NotTo(HaveOccurred())
			_, err = NewSigner("k", p384)
			Expect(err).To(HaveOccurred())
		})

		It("rejects an empty kid", func() {
			_, err := NewSigner("", priv)
			Expect(err).To(HaveOccurred())
		})

		It("loads a PKCS#8 PEM key file", func() {
			der, err := x509.MarshalPKCS8PrivateKey(priv)
			Expect(err).NotTo(HaveOccurred())
			path := filepath.Join(GinkgoT().TempDir(), "key.pem")
			Expect(os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600)).To(Succeed())

			fromFile, err := NewSignerFromPEMFile(jwksKidA, path)
			Expect(err).NotTo(HaveOccurred())
			claims, err := signAndValidate(newValidator(), fromFile, validClaims())
			Expect(err).NotTo(HaveOccurred())
			Expect(claims.Subject).To(Equal(jwksSubject))
		})

		It("renders a JWKS that the validator accepts", func() {
			claims, err := signAndValidate(newValidator(), signer, validClaims())
			Expect(err).NotTo(HaveOccurred())
			Expect(claims.Audience).To(ContainElement(config.Audience))
		})
	})

	Describe("round trip", func() {
		It("validates a token signed by the signer against the JWKS server", func() {
			claims, err := signAndValidate(newValidator(), signer, validClaims())
			Expect(err).NotTo(HaveOccurred())
			Expect(claims.Subject).To(Equal(jwksSubject))
			Expect(claims.Issuer).To(Equal(config.Issuer))
			Expect(hits.Load()).To(Equal(int32(1)))
		})

		It("accepts EdDSA and RS256 keys published in the JWKS", func() {
			edPub, edPriv, err := ed25519.GenerateKey(rand.Reader)
			Expect(err).NotTo(HaveOccurred())
			rsaPriv, err := rsa.GenerateKey(rand.Reader, 2048)
			Expect(err).NotTo(HaveOccurred())

			base, err := signer.JWKS()
			Expect(err).NotTo(HaveOccurred())
			edDoc, err := json.Marshal(jwksDocument{Keys: []jwkDocument{{
				Kty: "OKP", Crv: "Ed25519", Kid: jwksKidEd, Use: jwkUseSig,
				X: base64.RawURLEncoding.EncodeToString(edPub),
			}}})
			Expect(err).NotTo(HaveOccurred())
			rsaDoc, err := json.Marshal(jwksDocument{Keys: []jwkDocument{{
				Kty: "RSA", Kid: jwksKidRSA, Use: jwkUseSig, Alg: "RS256",
				N: base64.RawURLEncoding.EncodeToString(rsaPriv.N.Bytes()),
				E: base64.RawURLEncoding.EncodeToString([]byte{1, 0, 1}),
			}}})
			Expect(err).NotTo(HaveOccurred())
			publish(mergeJWKS(base, edDoc, rsaDoc))

			v := newValidator()
			edTok := jwt.NewWithClaims(jwt.SigningMethodEdDSA, validClaims())
			edTok.Header[jwkHeaderKid] = jwksKidEd
			edStr, err := edTok.SignedString(edPriv)
			Expect(err).NotTo(HaveOccurred())
			_, err = v.Validate(context.Background(), edStr)
			Expect(err).NotTo(HaveOccurred())

			rsTok := jwt.NewWithClaims(jwt.SigningMethodRS256, validClaims())
			rsTok.Header[jwkHeaderKid] = jwksKidRSA
			rsStr, err := rsTok.SignedString(rsaPriv)
			Expect(err).NotTo(HaveOccurred())
			_, err = v.Validate(context.Background(), rsStr)
			Expect(err).NotTo(HaveOccurred())
		})
	})

	Describe("key set refresh", func() {
		It("refreshes on an unknown kid, rate-limited to once per 30s", func() {
			v := newValidator()
			_, err := signAndValidate(v, signer, validClaims())
			Expect(err).NotTo(HaveOccurred())

			priv2, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			Expect(err).NotTo(HaveOccurred())
			signer2, err := NewSigner(jwksKidB, priv2)
			Expect(err).NotTo(HaveOccurred())
			base2, err := signer2.JWKS()
			Expect(err).NotTo(HaveOccurred())
			base1, err := signer.JWKS()
			Expect(err).NotTo(HaveOccurred())
			publish(mergeJWKS(base1, base2))

			// Within the rate-limit window the new kid is not fetched yet.
			_, err = signAndValidate(v, signer2, validClaims())
			Expect(err).To(MatchError(ErrInvalidToken))
			Expect(hits.Load()).To(Equal(int32(1)))

			now = now.Add(31 * time.Second)
			claims, err := signAndValidate(v, signer2, validClaims())
			Expect(err).NotTo(HaveOccurred())
			Expect(claims.Subject).To(Equal(jwksSubject))
			Expect(hits.Load()).To(Equal(int32(2)))
		})

		It("honors Cache-Control max-age when parsing", func() {
			Expect(cacheMaxAge("public, max-age=120")).To(Equal(2 * time.Minute))
			Expect(cacheMaxAge("")).To(Equal(defaultKeyTTL))
			Expect(cacheMaxAge("max-age=bogus")).To(Equal(defaultKeyTTL))
		})
	})

	Describe("refused inputs", func() {
		It("refuses alg none", func() {
			tok, err := jwt.NewWithClaims(jwt.SigningMethodNone, validClaims()).SignedString(jwt.UnsafeAllowNoneSignatureType)
			Expect(err).NotTo(HaveOccurred())
			_, err = newValidator().Validate(context.Background(), tok)
			Expect(err).To(MatchError(ErrInvalidToken))
		})

		It("refuses HMAC tokens in asymmetric mode", func() {
			tok := jwt.NewWithClaims(jwt.SigningMethodHS256, validClaims())
			tok.Header[jwkHeaderKid] = jwksKidA
			s, err := tok.SignedString([]byte("shared-secret"))
			Expect(err).NotTo(HaveOccurred())
			_, err = newValidator().Validate(context.Background(), s)
			Expect(err).To(MatchError(ErrInvalidToken))
		})

		for _, header := range []string{"jku", "x5u", "x5c"} {
			It("refuses a token carrying the "+header+" header", func() {
				tok := jwt.NewWithClaims(jwt.SigningMethodES256, validClaims())
				tok.Header[jwkHeaderKid] = jwksKidA
				tok.Header[header] = "https://attacker.example/keys"
				s, err := tok.SignedString(priv)
				Expect(err).NotTo(HaveOccurred())
				_, err = newValidator().Validate(context.Background(), s)
				Expect(err).To(MatchError(ErrInvalidToken))
			})
		}

		It("refuses a token without a kid", func() {
			s, err := jwt.NewWithClaims(jwt.SigningMethodES256, validClaims()).SignedString(priv)
			Expect(err).NotTo(HaveOccurred())
			_, err = newValidator().Validate(context.Background(), s)
			Expect(err).To(MatchError(ErrInvalidToken))
		})

		It("refuses a token whose kid is not in the JWKS", func() {
			other, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			Expect(err).NotTo(HaveOccurred())
			otherSigner, err := NewSigner("unknown", other)
			Expect(err).NotTo(HaveOccurred())
			_, err = signAndValidate(newValidator(), otherSigner, validClaims())
			Expect(err).To(MatchError(ErrInvalidToken))
		})

		It("refuses a token signed by a key with the right kid but a different key", func() {
			other, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			Expect(err).NotTo(HaveOccurred())
			forged, err := NewSigner(jwksKidA, other)
			Expect(err).NotTo(HaveOccurred())
			_, err = signAndValidate(newValidator(), forged, validClaims())
			Expect(err).To(MatchError(ErrInvalidToken))
		})

		It("refuses a token whose audience does not include the configured audience", func() {
			claims := validClaims()
			claims[testAud] = []string{"someone-else"}
			_, err := signAndValidate(newValidator(), signer, claims)
			Expect(err).To(MatchError(ErrInvalidToken))
		})

		It("refuses a token whose lifetime exceeds MaxTokenLifetime", func() {
			claims := validClaims()
			claims[testExp] = now.Add(time.Hour).Unix()
			_, err := signAndValidate(newValidator(), signer, claims)
			Expect(err).To(MatchError(ErrInvalidToken))
		})

		It("refuses an expired token beyond the clock skew", func() {
			claims := validClaims()
			claims[testExp] = now.Add(-2 * time.Minute).Unix()
			_, err := signAndValidate(newValidator(), signer, claims)
			Expect(err).To(MatchError(ErrTokenExpired))
		})

		It("accepts an expired token within the clock skew", func() {
			claims := validClaims()
			claims[testExp] = now.Add(-30 * time.Second).Unix()
			_, err := signAndValidate(newValidator(), signer, claims)
			Expect(err).NotTo(HaveOccurred())
		})

		It("refuses an iat in the future beyond the clock skew", func() {
			claims := validClaims()
			claims[testIat] = now.Add(5 * time.Minute).Unix()
			claims[testExp] = now.Add(10 * time.Minute).Unix()
			_, err := signAndValidate(newValidator(), signer, claims)
			Expect(err).To(MatchError(ErrInvalidToken))
		})

		It("refuses a token with an empty sub", func() {
			claims := validClaims()
			claims[testSub] = ""
			_, err := signAndValidate(newValidator(), signer, claims)
			Expect(err).To(MatchError(ErrInvalidToken))
		})
	})

	Describe("required claims", func() {
		for _, name := range []string{testSub, testIss, testAud, testExp, testIat} {
			It("refuses a token missing "+name, func() {
				claims := validClaims()
				delete(claims, name)
				_, err := signAndValidate(newValidator(), signer, claims)
				Expect(err).To(MatchError(ErrInvalidToken))
			})
		}
	})
})

var _ = Describe("Asymmetric key parsing", func() {
	It("skips keys with unsupported use, curve or size", func() {
		doc := []byte(`{"keys":[
			{"kty":"EC","crv":"P-384","kid":"p384","x":"","y":""},
			{"kty":"RSA","kid":"enc","use":"enc","n":"AQAB","e":"AQAB"},
			{"kty":"oct","kid":"sym","k":"c2VjcmV0"}
		]}`)
		keys, err := parseJWKS(doc)
		Expect(err).NotTo(HaveOccurred())
		Expect(keys).To(BeEmpty())
	})
})
