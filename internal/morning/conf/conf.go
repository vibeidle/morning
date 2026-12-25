// Package conf combines morning startup configuration; loading neither creates directories nor writes files back.
package conf

import (
	"math"
	"net/url"
	"path/filepath"
	"slices"

	"github.com/spf13/viper"

	baseconf "github.com/vibeidle/morning/internal/base/conf"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

// Config holds only process startup input; morning explicitly assembles components.
type Config struct {
	// InstalledChannels declares installed commands supervised for this process lifetime.
	InstalledChannels []InstalledChannelConfig `mapstructure:"installed_channels"`
	// CredentialRefs lists environment variable names HTTP tools may read; empty by default, and changes require a restart.
	CredentialRefs []string `mapstructure:"credential_refs"`
	// ModelProviders is a JSON array of model providers imported by id on each startup; empty by default. The environment is authoritative for imported connection fields.
	ModelProviders []ModelProviderConfig `mapstructure:"model_providers"`
	// HTTPAddrExplicit records input presence, including an explicit default address.
	HTTPAddrExplicit  bool                   `mapstructure:"-"`
	Home              string                 `mapstructure:"-"`
	HTTP              baseconf.HTTPConfig    `mapstructure:"http"`
	Auth              baseconf.AuthConfig    `mapstructure:"auth"`
	Log               xlog.LogConfig         `mapstructure:"log"`
	Database          DatabaseConfig         `mapstructure:"database"`
	Execution         ExecutionConfig        `mapstructure:"execution"`
	Channel           ChannelConfig          `mapstructure:"channel"`
	JWT               baseconf.JWTConfig     `mapstructure:"jwt"`
	Storage           baseconf.StorageConfig `mapstructure:"storage"`
	PublicURL         string                 `mapstructure:"public_url"`
	AdminKey          string                 `mapstructure:"admin_key"`
	PluginAutoApprove bool                   `mapstructure:"plugin_auto_approve"`
	PluginCatalog     string                 `mapstructure:"plugin_catalog"`
}

// SigningConfig uses the persisted private key and the authentication cookie name.
func (c *Config) SigningConfig(privateKey string) baseconf.JWTConfig {
	cfg := c.JWT
	cfg.PrivateKey = privateKey
	cfg.CookieName = c.Auth.CookieName
	return cfg
}

// ModelProviderConfig describes a provider from environment variables; its preset determines the protocol.
type ModelProviderConfig struct {
	// ID is the required reference name identifying an imported provider.
	ID string `mapstructure:"id"`
	// Preset is the required provider preset.
	Preset string `mapstructure:"preset"`
	// Name is the display name; empty preserves the existing name or uses the preset name.
	Name string `mapstructure:"name"`
	// BaseURL is the upstream URL; empty uses the preset default.
	BaseURL string `mapstructure:"baseURL"`
	// APIKey is the credential.
	APIKey string `mapstructure:"apiKey"`
	// Models lists upstream model names to declare; missing models are added without deleting models added through the UI.
	Models []string `mapstructure:"models"`
}

// DatabaseConfig is deployment input; an empty SQLitePath resolves to HOME/db/morning.db during application assembly.
type DatabaseConfig struct {
	Backend     string `mapstructure:"backend"`
	SQLitePath  string `mapstructure:"sqlite_path"`
	PostgresDSN string `mapstructure:"postgres_dsn"`
}

// ExecutionConfig controls execution concurrency and total timeout; the SQLite execution database is fixed at HOME/db/workflow.db.
type ExecutionConfig struct {
	// MaxParallel is the shared step concurrency limit per execution pool; Chat executes independently.
	MaxParallel int `mapstructure:"max_parallel"`
	// MaxConcurrent limits in-flight Runs; a full pool rejects work instead of queuing it.
	MaxConcurrent int `mapstructure:"max_concurrent"`
	// RunTimeoutSeconds is the total timeout for Runs without an explicit limit, including all installed-function work; 0 means no overall deadline.
	RunTimeoutSeconds int `mapstructure:"run_timeout_seconds"`
}

// maxRunTimeoutSeconds is the largest second count that converts to time.Duration without overflow, about 292 years.
const maxRunTimeoutSeconds = math.MaxInt64 / 1_000_000_000

// ChannelConfig expresses time values explicitly in seconds; runtime components own connection and event capacity.
type ChannelConfig struct {
	MaxConnections     int `mapstructure:"max_connections"`
	CallTimeoutSeconds int `mapstructure:"call_timeout_seconds"`
	// ToolTimeoutMaxSeconds caps the total JSON timeout declared by a Channel.
	ToolTimeoutMaxSeconds int `mapstructure:"tool_timeout_max_seconds"`
	// ToolCallRetentionDays is the number of days to retain finished calls.
	ToolCallRetentionDays int `mapstructure:"tool_call_retention_days"`
	// ToolCallRetentionCount is the soft count limit for call logs.
	ToolCallRetentionCount int `mapstructure:"tool_call_retention_count"`
}

// ServiceName returns the default HOME directory name.
func (*Config) ServiceName() string { return "morning" }

// EnvPrefix returns the environment key prefix for the process and .env.
func (*Config) EnvPrefix() string { return "MORNING" }

// SetHome accepts the absolute path resolved by confm without performing I/O.
func (c *Config) SetHome(home string) { c.Home = home }

// SetDefaults listens on loopback by default and uses the service's HOME/logs directory for logs.
func (c *Config) SetDefaults(v *viper.Viper) {
	v.SetDefault("http.addr", "127.0.0.1:5031")
	v.SetDefault("http.read_header_timeout_seconds", 5)
	v.SetDefault("http.read_timeout_seconds", 30)
	v.SetDefault("http.write_timeout_seconds", 40)
	v.SetDefault("http.idle_timeout_seconds", 60)
	v.SetDefault("http.shutdown_timeout_seconds", 10)
	v.SetDefault("http.max_header_bytes", 1048576)
	v.SetDefault("log.level", "info")
	v.SetDefault("log.dir", filepath.Join(c.Home, "logs"))
	v.SetDefault("auth.cookie_name", "morning_session")
	v.SetDefault("database.backend", "sqlite")
	v.SetDefault("execution.max_concurrent", 16)
	v.SetDefault("execution.max_parallel", 10)
	v.SetDefault("execution.run_timeout_seconds", 0)
	v.SetDefault("channel.max_connections", 256)
	v.SetDefault("channel.call_timeout_seconds", 30)
	v.SetDefault("channel.tool_timeout_max_seconds", 600)
	v.SetDefault("channel.tool_call_retention_days", 7)
	v.SetDefault("channel.tool_call_retention_count", 100000)
	v.SetDefault("admin_key", "")
	v.SetDefault("plugin_auto_approve", false)
	v.SetDefault("jwt.issuer", "morning")
	v.SetDefault("jwt.audience", "morning")
	v.SetDefault("jwt.expiry_seconds", 604800)
	v.SetDefault("jwt.renew_before_seconds", 172800)
	v.SetDefault("jwt.secure", false)
}

// Validate checks configuration without performing I/O.
func (c *Config) Validate() error {
	if err := validateInstalledChannels(c.InstalledChannels); err != nil {
		return err
	}
	if c.Execution.MaxConcurrent < 1 || c.Execution.MaxParallel < 1 {
		return errors.ErrInvalidArgument.New("Execution concurrency must be positive.")
	}
	if c.Execution.RunTimeoutSeconds < 0 || c.Execution.RunTimeoutSeconds > maxRunTimeoutSeconds {
		return errors.ErrInvalidArgument.New("Execution run timeout must be non-negative and fit a duration in seconds.")
	}
	if c.PublicURL != "" {
		u, err := url.Parse(c.PublicURL)
		if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") || (u.Scheme != "http" && u.Scheme != "https") {
			return errors.ErrInvalidArgument.New("Public URL must be an HTTP origin.")
		}
	}
	if err := c.HTTP.Validate(); err != nil {
		return err
	}
	if err := c.Auth.Validate(); err != nil {
		return err
	}
	if c.Database.Backend != "sqlite" && c.Database.Backend != "postgres" {
		return errors.ErrInvalidArgument.New("Database backend must be sqlite or postgres.")
	}
	if c.Database.Backend == "postgres" && (c.Database.PostgresDSN == "" || c.Database.SQLitePath != "") || c.Database.Backend == "sqlite" && c.Database.PostgresDSN != "" {
		return errors.ErrInvalidArgument.New("Database connection options must match the selected backend.")
	}
	if c.Channel.MaxConnections < 1 || c.Channel.MaxConnections > 10000 || c.Channel.CallTimeoutSeconds < 1 || c.Channel.CallTimeoutSeconds > 300 || c.Channel.CallTimeoutSeconds > c.Channel.ToolTimeoutMaxSeconds || c.Channel.ToolTimeoutMaxSeconds > 3600 || c.Channel.ToolCallRetentionDays < 1 || c.Channel.ToolCallRetentionDays > 365 || c.Channel.ToolCallRetentionCount < 1000 || c.Channel.ToolCallRetentionCount > 10000000 {
		return errors.ErrInvalidArgument.New("Invalid channels capacity or call timeout.")
	}
	return nil
}

// FieldsProvided retains HTTP address ownership without re-reading configuration sources.
func (c *Config) FieldsProvided(fields []string) {
	c.HTTPAddrExplicit = slices.Contains(fields, "http.addr")
}
