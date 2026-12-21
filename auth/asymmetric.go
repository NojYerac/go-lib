package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// asymmetricAlgs is the allowlist for asymmetric mode. none and HMAC are
// never accepted there.
var asymmetricAlgs = []string{
	jwt.SigningMethodES256.Alg(),
	jwt.SigningMethodEdDSA.Alg(),
	jwt.SigningMethodRS256.Alg(),
}

// refusedHeaders are key-location headers that would let a token point the
// validator at keys it did not get from the configured JWKS.
var refusedHeaders = []string{"jku", "x5u", "x5c"}

// requiredClaims are the claims that asymmetric mode insists on.
var requiredClaims = []string{"sub", "iss", "aud", "exp", "iat"}

func (v *validator) validateAsymmetric(ctx context.Context, token string) (*Claims, error) {
	parsed, err := jwt.Parse(
		token,
		func(t *jwt.Token) (any, error) {
			return v.keyFor(ctx, t)
		},
		jwt.WithValidMethods(asymmetricAlgs),
		jwt.WithAudience(v.config.Audience),
		jwt.WithIssuer(v.config.Issuer),
		jwt.WithLeeway(v.config.ClockSkew),
		jwt.WithTimeFunc(v.nowFn),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
	)
	if err != nil {
		return nil, mapJWTError(err)
	}

	mapClaims, ok := parsed.Claims.(jwt.MapClaims)
	if !ok {
		return nil, ErrInvalidToken
	}
	for _, name := range requiredClaims {
		if _, present := mapClaims[name]; !present {
			return nil, fmt.Errorf("missing required claim %q: %w", name, ErrInvalidToken)
		}
	}
	if claimString(mapClaims, "sub") == "" {
		return nil, fmt.Errorf("empty required claim \"sub\": %w", ErrInvalidToken)
	}
	claims := claimsFromMap(mapClaims)
	if claims.IssuedAt.IsZero() || claims.ExpiresAt.IsZero() {
		return nil, fmt.Errorf("iat and exp must be numeric: %w", ErrInvalidToken)
	}
	if maxLife := v.config.MaxTokenLifetime; maxLife > 0 && claims.ExpiresAt.Sub(claims.IssuedAt) > maxLife {
		return nil, fmt.Errorf("token lifetime exceeds %s: %w", maxLife, ErrInvalidToken)
	}
	return claims, nil
}

// keyFor selects the verification key for a token. It runs after the parser
// has already restricted the algorithm to asymmetricAlgs.
func (v *validator) keyFor(ctx context.Context, t *jwt.Token) (any, error) {
	for _, h := range refusedHeaders {
		if _, present := t.Header[h]; present {
			return nil, fmt.Errorf("refused header %q: %w", h, ErrInvalidToken)
		}
	}
	kid, _ := t.Header[jwkHeaderKid].(string)
	if strings.TrimSpace(kid) == "" {
		return nil, fmt.Errorf("missing kid header: %w", ErrInvalidToken)
	}
	key, err := v.keys.lookup(ctx, kid)
	if err != nil {
		return nil, err
	}
	// The algorithm comes from the key, not the token: the token's alg must
	// match the alg implied by the JWK.
	if t.Method.Alg() != key.alg {
		return nil, fmt.Errorf("alg %q does not match key %q: %w", t.Method.Alg(), key.alg, ErrInvalidToken)
	}
	return key.key, nil
}

// verifyKeyType double-checks that a key's Go type matches its alg.
func verifyKeyType(alg string, key any) error {
	switch alg {
	case algES256:
		if _, ok := key.(*ecdsa.PublicKey); ok {
			return nil
		}
	case algEdDSA:
		if _, ok := key.(ed25519.PublicKey); ok {
			return nil
		}
	case algRS256:
		if _, ok := key.(*rsa.PublicKey); ok {
			return nil
		}
	}
	return errors.New("key type does not match alg " + alg)
}

// defaultKeyTTL applies when the JWKS response carries no max-age.
const defaultKeyTTL = 5 * time.Minute
