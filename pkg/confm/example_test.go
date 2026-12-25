package confm_test

import (
	"fmt"
	"path/filepath"

	"github.com/spf13/viper"

	"github.com/vibeidle/morning/pkg/confm"
	"github.com/vibeidle/morning/pkg/errors"
)

type exampleConfig struct {
	Home string `mapstructure:"-"`
	Port int    `mapstructure:"port" validate:"required"`
}

func (*exampleConfig) ServiceName() string        { return "example" }
func (*exampleConfig) EnvPrefix() string          { return "EXAMPLE" }
func (c *exampleConfig) SetHome(home string)      { c.Home = home }
func (*exampleConfig) SetDefaults(v *viper.Viper) { v.SetDefault("port", 8080) }
func (c *exampleConfig) Validate() error {
	if c.Port < 1 || c.Port > 65535 {
		return errors.ErrInvalidArgument.New("invalid listen port")
	}
	return nil
}

// ExampleLoad prints "true 8080" from the defaults without depending on local files or environment variables.
// Normal startup calls Load without these overrides to read EXAMPLE_HOME/.env and EXAMPLE_PORT.
// Assembly receives a snapshot; the loader does not create HOME or write files.
func ExampleLoad() {
	cfg, err := confm.Load[exampleConfig](confm.WithEnvPrefix(""), confm.WithEnvFiles(), confm.WithDisableEnv(true))
	if err != nil {
		panic(err)
	}
	fmt.Println(filepath.IsAbs(cfg.Home), cfg.Port)
}
