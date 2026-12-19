package config

import (
	"strings"

	"github.com/go-playground/validator/v10"
)

var customValidators = map[string]validator.Func{
	"pub_key": func(fl validator.FieldLevel) bool {
		s := fl.Field().String()
		return strings.HasPrefix(s, "-----BEGIN PUBLIC KEY-----") &&
			strings.HasSuffix(s, "-----END PUBLIC KEY-----")
	},
	"priv_ec_key": func(fl validator.FieldLevel) bool {
		s := fl.Field().String()
		return strings.HasPrefix(s, "-----BEGIN EC PRIVATE KEY-----") &&
			strings.HasSuffix(s, "-----END EC PRIVATE KEY-----")
	},
	"key_value_list": func(fl validator.FieldLevel) bool {
		return isKeyValueList(fl.Field().String())
	},
}

// isKeyValueList reports whether s is a comma-separated list of key=value
// pairs where every key and value is non-empty after trimming spaces.
func isKeyValueList(s string) bool {
	for _, pair := range strings.Split(s, ",") {
		key, value, ok := strings.Cut(strings.TrimSpace(pair), "=")
		if !ok || strings.TrimSpace(key) == "" || strings.TrimSpace(value) == "" {
			return false
		}
	}
	return true
}
