package conf

import (
	"net"
	"strconv"

	"github.com/vibeidle/morning/pkg/errors"
)

// HTTPConfig configures one TCP service; time limits must be positive to avoid accidentally disabling resource protection.
type HTTPConfig struct {
	Addr                     string   `mapstructure:"addr"`
	ReadHeaderTimeoutSeconds int      `mapstructure:"read_header_timeout_seconds"`
	ReadTimeoutSeconds       int      `mapstructure:"read_timeout_seconds"`
	WriteTimeoutSeconds      int      `mapstructure:"write_timeout_seconds"`
	IdleTimeoutSeconds       int      `mapstructure:"idle_timeout_seconds"`
	ShutdownTimeoutSeconds   int      `mapstructure:"shutdown_timeout_seconds"`
	MaxHeaderBytes           int      `mapstructure:"max_header_bytes"`
	TrustedProxies           []string `mapstructure:"trusted_proxies"`
}

// Validate checks listening parameters and numeric ranges; time limits are in seconds and converted when constructing the service.
func (c HTTPConfig) Validate() error {
	var violations []errors.Violation
	_, port, splitErr := net.SplitHostPort(c.Addr)
	n, portErr := strconv.Atoi(port)
	if splitErr != nil || portErr != nil || n < 0 || n > 65535 {
		violations = append(violations, errors.Violation{Path: "http.addr", Code: "invalid_address", Message: "Use host:port with a numeric port from 0 to 65535; bracket IPv6 addresses."})
	}
	for _, field := range []struct {
		name  string
		value int
	}{
		{"read_header_timeout_seconds", c.ReadHeaderTimeoutSeconds},
		{"read_timeout_seconds", c.ReadTimeoutSeconds},
		{"write_timeout_seconds", c.WriteTimeoutSeconds},
		{"idle_timeout_seconds", c.IdleTimeoutSeconds},
		{"shutdown_timeout_seconds", c.ShutdownTimeoutSeconds},
	} {
		if field.value <= 0 || field.value > 2147483647 {
			violations = append(violations, errors.Violation{Path: "http." + field.name, Code: "out_of_range", Message: "Use an integer number of seconds from 1 to 2147483647."})
		}
	}
	if c.MaxHeaderBytes <= 0 {
		violations = append(violations, errors.Violation{Path: "http.max_header_bytes", Code: "positive", Message: "Use a positive number of bytes."})
	}
	if len(violations) != 0 {
		return errors.WithViolations(errors.ErrInvalidArgument.New("Invalid HTTP configuration."), violations...)
	}
	return nil
}
