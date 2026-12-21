package auth

import "time"

type Configuration struct {
	Issuer     string `config:"auth_issuer" validate:"required"`
	Audience   string `config:"auth_audience" validate:"required"`
	HMACSecret string `config:"auth_hmac_secret" validate:"required_without=JWKSURL"`
	// JWKSURL selects asymmetric mode when set: tokens are verified with the
	// public keys published at this URL. HMACSecret is ignored in that mode.
	JWKSURL string `config:"auth_jwks_url" validate:"omitempty,url"`
	// MaxTokenLifetime bounds exp-iat in asymmetric mode. Zero disables the check.
	MaxTokenLifetime time.Duration `config:"auth_max_token_lifetime" validate:"min=0s"`
	ClockSkew        time.Duration `config:"auth_clock_skew" validate:"min=0s"`
}

// NewConfiguration returns the HMAC-mode defaults (ClockSkew 30s).
func NewConfiguration() *Configuration {
	return &Configuration{
		ClockSkew: 30 * time.Second,
	}
}

// NewJWKSConfiguration returns asymmetric-mode defaults (ClockSkew 60s).
// Set JWKSURL, Issuer and Audience before use.
func NewJWKSConfiguration() *Configuration {
	return &Configuration{
		ClockSkew: 60 * time.Second,
	}
}
