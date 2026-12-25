// Package conf defines configuration values whose consumers own initialization and runtime conversion.
package conf

import (
	"net/http"

	"github.com/vibeidle/morning/pkg/errors"
)

// AuthConfig provides authentication transport parameters; the domain injects credential verification and permission rules.
type AuthConfig struct {
	CookieName string `mapstructure:"cookie_name"`
}

// Validate checks the Cookie name without creating credentials or performing I/O.
func (c AuthConfig) Validate() error {
	if c.CookieName == "" || (&http.Cookie{Name: c.CookieName, Value: "test"}).Valid() != nil {
		return errors.WithViolations(errors.ErrInvalidArgument.New("Invalid authentication configuration."), errors.Violation{
			Path: "auth.cookie_name", Code: "invalid_cookie_name", Message: "Use a valid nonempty HTTP cookie name.",
		})
	}
	return nil
}
