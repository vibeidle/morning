package conf

import (
	"fmt"
	"path/filepath"
	"strings"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// InstalledChannelConfig declares an installed executable; no command is downloaded or interpreted by a shell.
type InstalledChannelConfig struct {
	Name        string            `mapstructure:"name"`
	Command     string            `mapstructure:"command"`
	Args        []string          `mapstructure:"args"`
	Dir         string            `mapstructure:"dir"`
	FileRoot    string            `mapstructure:"fileRoot"`
	ChannelType string            `mapstructure:"channelType"`
	AccountID   string            `mapstructure:"accountID"`
	Transport   string            `mapstructure:"transport"`
	Enabled     bool              `mapstructure:"enabled"`
	Env         map[string]string `mapstructure:"env"`
}

func validateInstalledChannels(entries []InstalledChannelConfig) error {
	names, identities := make(map[string]bool), make(map[[2]string]bool)
	for i, entry := range entries {
		invalid := func(field, message string) error {
			return errors.WithViolations(errors.ErrInvalidArgument.New("Invalid installed Channel configuration."), errors.Violation{Path: fmt.Sprintf("installed_channels[%d].%s", i, field), Code: "invalid_value", Message: message})
		}
		if !base.ValidKey(entry.Name) || names[entry.Name] {
			return invalid("name", "Use a nonempty, unique name.")
		}
		names[entry.Name] = true
		if !filepath.IsAbs(entry.Command) || strings.ContainsRune(entry.Command, 0) {
			return invalid("command", "Use an absolute executable path without NUL.")
		}
		if !filepath.IsAbs(entry.Dir) || strings.ContainsRune(entry.Dir, 0) {
			return invalid("dir", "Use an absolute working directory without NUL.")
		}
		if entry.FileRoot != "" && (!filepath.IsAbs(entry.FileRoot) || strings.ContainsRune(entry.FileRoot, 0)) {
			return invalid("fileRoot", "Use an absolute file root directory without NUL.")
		}
		if base.ValidateAccount(entry.ChannelType, entry.AccountID) != nil {
			return invalid("channelType", "Use a valid external Channel identity.")
		}
		if entry.Transport != "" && entry.Transport != "stdio" {
			return invalid("transport", "Use empty (default socket) or stdio.")
		}
		identity := [2]string{entry.ChannelType, entry.AccountID}
		if identities[identity] {
			return invalid("accountID", "Use a unique Channel type and account ID pair.")
		}
		identities[identity] = true
		for _, arg := range entry.Args {
			if strings.ContainsRune(arg, 0) {
				return invalid("args", "Arguments must not contain NUL.")
			}
		}
		for key, value := range entry.Env {
			if key == "" || strings.ContainsAny(key, "=\x00") || strings.ContainsRune(value, 0) {
				return invalid("env", "Use nonempty environment names without equals or NUL, and values without NUL.")
			}
			switch strings.ToUpper(key) {
			case "MORNING_CHANNEL_ADDRESS", "MORNING_CHANNEL_SUPERVISED", "MORNING_CHANNEL_TYPE", "MORNING_CHANNEL_ACCOUNT_ID", "MORNING_CHANNEL_TRANSPORT", "MORNING_CHANNEL_ID", "MORNING_CHANNEL_FILE_ROOT", "MORNING_INSTALLED_CHANNELS":
				return invalid("env", "Supervisor environment variables cannot be overridden.")
			}
		}
	}
	return nil
}
