package auth

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/asn1"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"

	"github.com/golang-jwt/jwt/v5"
)

// Signer issues ES256 tokens with an ECDSA P-256 key and a fixed kid.
type Signer struct {
	key crypto.Signer
	kid string
}

// NewSigner wraps a P-256 crypto.Signer. The kid is published in the JWKS and
// placed in every token header.
func NewSigner(kid string, key crypto.Signer) (*Signer, error) {
	if kid == "" {
		return nil, errors.New("auth signer: kid is required")
	}
	if key == nil {
		return nil, errors.New("auth signer: key is required")
	}
	pub, ok := key.Public().(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		return nil, errors.New("auth signer: key must be ECDSA P-256")
	}
	return &Signer{key: key, kid: kid}, nil
}

// NewSignerFromPEMFile loads a P-256 private key from a PEM file (PKCS#8 or SEC1).
func NewSignerFromPEMFile(kid, path string) (*Signer, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- operator-supplied key path
	if err != nil {
		return nil, fmt.Errorf("auth signer: read key: %w", err)
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("auth signer: no PEM block in key file")
	}
	var key any
	if key, err = x509.ParsePKCS8PrivateKey(block.Bytes); err != nil {
		key, err = x509.ParseECPrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("auth signer: parse key: %w", err)
		}
	}
	ecKey, ok := key.(*ecdsa.PrivateKey)
	if !ok {
		return nil, errors.New("auth signer: key is not ECDSA")
	}
	return NewSigner(kid, ecKey)
}

// Sign returns a compact ES256 JWT for claims with the signer's kid in the header.
func (s *Signer) Sign(claims jwt.Claims) (string, error) {
	token := jwt.NewWithClaims(jwt.SigningMethodES256, claims)
	token.Header[jwkHeaderKid] = s.kid
	signingString, err := token.SigningString()
	if err != nil {
		return "", fmt.Errorf("auth signer: encode: %w", err)
	}
	digest := sha256.Sum256([]byte(signingString))
	der, err := s.key.Sign(rand.Reader, digest[:], crypto.SHA256)
	if err != nil {
		return "", fmt.Errorf("auth signer: sign: %w", err)
	}
	var sig struct{ R, S *big.Int }
	if _, err := asn1.Unmarshal(der, &sig); err != nil {
		return "", fmt.Errorf("auth signer: decode signature: %w", err)
	}
	// JWS ES256 signature is the fixed-width R || S (32 bytes each).
	raw := make([]byte, 64)
	sig.R.FillBytes(raw[:32])
	sig.S.FillBytes(raw[32:])
	return signingString + "." + base64.RawURLEncoding.EncodeToString(raw), nil
}

// JWKS renders the public key as a JWKS document containing one ES256 key.
func (s *Signer) JWKS() ([]byte, error) {
	pub := s.key.Public().(*ecdsa.PublicKey) // checked in NewSigner
	point, err := pub.Bytes()                // uncompressed SEC1 point: 0x04 || X || Y
	if err != nil {
		return nil, fmt.Errorf("auth signer: encode public key: %w", err)
	}
	if len(point) != 65 {
		return nil, errors.New("auth signer: unexpected public key encoding")
	}
	doc := jwksDocument{Keys: []jwkDocument{{
		Kty: jwkKtyEC,
		Kid: s.kid,
		Use: jwkUseSig,
		Alg: algES256,
		Crv: jwkCrvP256,
		X:   base64.RawURLEncoding.EncodeToString(point[1:33]),
		Y:   base64.RawURLEncoding.EncodeToString(point[33:65]),
	}}}
	return json.Marshal(doc)
}
