package confm

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/viper"

	"github.com/vibeidle/morning/pkg/errors"
)

// Configurable is implemented by application configuration to provide service identity, environment prefix, and HOME-dependent defaults.
// The HOME field should use mapstructure:"-"; the loader sets it before and after decoding.
type Configurable interface {
	// ServiceName returns the default HOME directory name without path separators.
	ServiceName() string
	// EnvPrefix returns the environment variable prefix; empty means no prefix and no dedicated HOME environment key lookup.
	EnvPrefix() string
	// SetDefaults registers defaults in this load's independent Viper after HOME is set.
	SetDefaults(*viper.Viper)
	// SetHome stores the absolute path resolved by the loader and should perform no I/O.
	SetHome(string)
}

// ResolveHomeDir prefers {envPrefix}_HOME, otherwise returning .{serviceName} under the user's home directory.
// It returns an absolute path without creating directories; explicit empty values, invalid service names, or unresolved user home directories return errors.
// HOME must come from the process environment; an .env file that has not yet been located cannot determine its own directory.
func ResolveHomeDir(envPrefix, serviceName string) (string, error) {
	if serviceName == "" || serviceName == "." || serviceName == ".." || strings.ContainsAny(serviceName, `/\`) {
		return "", errors.ErrInvalidArgument.New("confm: service name must be a directory name")
	}
	var dir string
	if envPrefix != "" {
		if value, ok := os.LookupEnv(strings.ToUpper(envPrefix) + "_HOME"); ok {
			if strings.TrimSpace(value) == "" {
				return "", errors.ErrInvalidArgument.New("confm: explicit home directory is empty")
			}
			dir = value
		}
	}
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", errors.ErrInvalidArgument.Wrap(err, "confm: resolve user home directory")
		}
		dir = filepath.Join(home, "."+serviceName)
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", errors.ErrInvalidArgument.Wrap(err, "confm: resolve absolute home directory")
	}
	return dir, nil
}

// EnsureDir explicitly creates a runtime directory and returns the joined path; it does not save configuration files.
// Load does not call it; applications call it when they need runtime directories for databases, logs, or similar resources.
func EnsureDir(elem ...string) (string, error) {
	dir := filepath.Join(elem...)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", errors.ErrInternal.Wrap(err, "confm: create runtime directory")
	}
	return dir, nil
}

// Load initializes application configuration: resolve HOME, set HOME, apply defaults, load and decode environment input, then validate.
// It reads optional HOME/.env by default; files specified by WithEnvFiles must exist.
// Each call returns independent configuration without creating HOME, writing configuration files, or changing the process environment.
func Load[T any, PT interface {
	*T
	Configurable
}](opts ...Option) (*T, error) {
	cfg := new(T)
	app := PT(cfg)
	o := options{envPrefix: app.EnvPrefix(), setDefault: app.SetDefaults}
	for _, option := range opts {
		option(&o)
	}
	home, err := ResolveHomeDir(o.envPrefix, app.ServiceName())
	if err != nil {
		return nil, err
	}
	app.SetHome(home)
	if err := decode(cfg, o, filepath.Join(home, ".env")); err != nil {
		return nil, err
	}
	app.SetHome(home)
	if err := validate(cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}
