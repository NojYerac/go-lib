package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// jwksMinRefresh rate-limits fetches of the key set (unknown kid or expiry).
	jwksMinRefresh = 30 * time.Second
	jwksMaxBody    = 1 << 20
	jwksTimeout    = 10 * time.Second

	algES256 = "ES256"
	algEdDSA = "EdDSA"
	algRS256 = "RS256"

	jwkKtyEC      = "EC"
	jwkKtyOKP     = "OKP"
	jwkKtyRSA     = "RSA"
	jwkCrvP256    = "P-256"
	jwkCrvEd25519 = "Ed25519"
	jwkUseSig     = "sig"
	jwkHeaderKid  = "kid"
)

// jwkKey is a verification key taken from the JWKS, with the algorithm it implies.
type jwkKey struct {
	alg string
	key any
}

// jwksCache fetches and caches a JWKS document, keyed by kid.
type jwksCache struct {
	url        string
	client     *http.Client
	now        func() time.Time
	minRefresh time.Duration

	mu          sync.Mutex
	keys        map[string]jwkKey
	expires     time.Time
	lastAttempt time.Time
}

func newJWKSCache(url string, now func() time.Time, client *http.Client) *jwksCache {
	if client == nil {
		client = &http.Client{Timeout: jwksTimeout}
	}
	return &jwksCache{
		url:        url,
		client:     client,
		now:        now,
		minRefresh: jwksMinRefresh,
	}
}

// lookup returns the key for kid. It refreshes the cache when the key set has
// expired or kid is unknown, subject to the refresh rate limit.
func (c *jwksCache) lookup(ctx context.Context, kid string) (jwkKey, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := c.now()
	fresh := !c.expires.IsZero() && now.Before(c.expires)
	if fresh {
		if k, ok := c.keys[kid]; ok {
			return k, nil
		}
	}
	if !c.lastAttempt.IsZero() && now.Sub(c.lastAttempt) < c.minRefresh {
		if !fresh {
			return jwkKey{}, fmt.Errorf("key set stale and refresh rate-limited: %w", ErrInvalidToken)
		}
		return jwkKey{}, fmt.Errorf("unknown kid %q: %w", kid, ErrInvalidToken)
	}

	c.lastAttempt = now
	if err := c.fetchLocked(ctx, now); err != nil {
		return jwkKey{}, err
	}
	if k, ok := c.keys[kid]; ok {
		return k, nil
	}
	return jwkKey{}, fmt.Errorf("unknown kid %q: %w", kid, ErrInvalidToken)
}

func (c *jwksCache) fetchLocked(ctx context.Context, now time.Time) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url, http.NoBody)
	if err != nil {
		return fmt.Errorf("jwks request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("jwks fetch: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("jwks fetch: status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, jwksMaxBody+1))
	if err != nil {
		return fmt.Errorf("jwks read: %w", err)
	}
	if len(body) > jwksMaxBody {
		return errors.New("jwks document too large")
	}
	keys, err := parseJWKS(body)
	if err != nil {
		return err
	}

	c.keys = keys
	c.expires = now.Add(cacheMaxAge(resp.Header.Get("Cache-Control")))
	return nil
}

// cacheMaxAge reads max-age from a Cache-Control header, defaulting to defaultKeyTTL.
func cacheMaxAge(header string) time.Duration {
	for _, directive := range strings.Split(header, ",") {
		name, value, found := strings.Cut(strings.TrimSpace(directive), "=")
		if !found || !strings.EqualFold(name, "max-age") {
			continue
		}
		seconds, err := strconv.ParseInt(strings.Trim(value, `"`), 10, 64)
		if err != nil || seconds < 0 {
			break
		}
		return time.Duration(seconds) * time.Second
	}
	return defaultKeyTTL
}

type jwkDocument struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Use string `json:"use"`
	Alg string `json:"alg"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
	N   string `json:"n"`
	E   string `json:"e"`
}

type jwksDocument struct {
	Keys []jwkDocument `json:"keys"`
}

// parseJWKS converts a JWKS document into kid-indexed verification keys.
// Keys with unsupported types, curves, uses or algorithms are skipped.
func parseJWKS(body []byte) (map[string]jwkKey, error) {
	var doc jwksDocument
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("jwks decode: %w", err)
	}
	keys := make(map[string]jwkKey, len(doc.Keys))
	for i := range doc.Keys {
		raw := &doc.Keys[i]
		if raw.Kid == "" || (raw.Use != "" && raw.Use != jwkUseSig) {
			continue
		}
		k, err := raw.toKey()
		if err != nil {
			continue
		}
		keys[raw.Kid] = k
	}
	return keys, nil
}

func (j *jwkDocument) toKey() (jwkKey, error) {
	var (
		alg string
		key any
		err error
	)
	switch j.Kty {
	case jwkKtyEC:
		if j.Crv != jwkCrvP256 {
			return jwkKey{}, errors.New("unsupported EC curve")
		}
		alg = algES256
		key, err = ecKey(j.X, j.Y)
	case jwkKtyOKP:
		if j.Crv != jwkCrvEd25519 {
			return jwkKey{}, errors.New("unsupported OKP curve")
		}
		alg = algEdDSA
		key, err = okpKey(j.X)
	case jwkKtyRSA:
		alg = algRS256
		key, err = rsaKey(j.N, j.E)
	default:
		return jwkKey{}, errors.New("unsupported kty")
	}
	if err != nil {
		return jwkKey{}, err
	}
	if j.Alg != "" && j.Alg != alg {
		return jwkKey{}, errors.New("jwk alg does not match key type")
	}
	if err := verifyKeyType(alg, key); err != nil {
		return jwkKey{}, err
	}
	return jwkKey{alg: alg, key: key}, nil
}

// ecKey builds a P-256 public key from base64url coordinates. The point is
// validated to lie on the curve by ParseUncompressedPublicKey.
func ecKey(xs, ys string) (*ecdsa.PublicKey, error) {
	x, errX := base64.RawURLEncoding.DecodeString(xs)
	y, errY := base64.RawURLEncoding.DecodeString(ys)
	if errX != nil || errY != nil || len(x) != 32 || len(y) != 32 {
		return nil, errors.New("invalid P-256 coordinate")
	}
	point := make([]byte, 0, 65)
	point = append(point, 0x04)
	point = append(point, x...)
	point = append(point, y...)
	return ecdsa.ParseUncompressedPublicKey(elliptic.P256(), point)
}

func okpKey(xs string) (ed25519.PublicKey, error) {
	raw, err := base64.RawURLEncoding.DecodeString(xs)
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return nil, errors.New("invalid Ed25519 key")
	}
	return ed25519.PublicKey(raw), nil
}

const minRSABits = 2048

func rsaKey(ns, es string) (*rsa.PublicKey, error) {
	nRaw, err := base64.RawURLEncoding.DecodeString(ns)
	if err != nil || len(nRaw) == 0 {
		return nil, errors.New("invalid RSA modulus")
	}
	eRaw, err := base64.RawURLEncoding.DecodeString(es)
	if err != nil || len(eRaw) == 0 || len(eRaw) > 4 {
		return nil, errors.New("invalid RSA exponent")
	}
	n := new(big.Int).SetBytes(nRaw)
	if n.BitLen() < minRSABits {
		return nil, errors.New("RSA key too small")
	}
	e := 0
	for _, b := range eRaw {
		e = e<<8 | int(b)
	}
	if e < 3 || e%2 == 0 {
		return nil, errors.New("invalid RSA exponent")
	}
	return &rsa.PublicKey{N: n, E: e}, nil
}
