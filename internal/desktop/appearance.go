package desktop

import (
	stderrors "errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo"
	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/pkg/xlog"
)

// appearanceTheme is the app-wide appearance supplied by mygo.
type appearanceTheme interface {
	Source() mygo.ThemeSource
	SetSource(mygo.ThemeSource)
}

// parseAppearance validates a desktop appearance mode string.
func parseAppearance(raw string) (mygo.ThemeSource, bool) {
	switch mygo.ThemeSource(strings.TrimSpace(raw)) {
	case mygo.ThemeSystem:
		return mygo.ThemeSystem, true
	case mygo.ThemeLight:
		return mygo.ThemeLight, true
	case mygo.ThemeDark:
		return mygo.ThemeDark, true
	default:
		return mygo.ThemeSystem, false
	}
}

// windowBackgroundColor returns the native window fill matching the active appearance mode.
func windowBackgroundColor(source mygo.ThemeSource) string {
	switch source {
	case mygo.ThemeLight:
		return "#ffffff"
	case mygo.ThemeDark:
		return "#19191b"
	default:
		return "light-dark(#ffffff, #19191b)"
	}
}

// loadAppearance restores the saved choice before the first window is created.
// Keep it beside mygo's window state, within this instance's desktop data.
func loadAppearance(home string, theme appearanceTheme, logger zerolog.Logger) {
	path := filepath.Join(home, "desktop", "appearance")
	b, err := os.ReadFile(path)
	if err != nil && !stderrors.Is(err, os.ErrNotExist) {
		b = nil
		xlog.WithError(logger.Warn(), err).Msg("Cannot read desktop appearance; following system")
	}
	source, ok := parseAppearance(string(b))
	if !ok {
		source = mygo.ThemeSystem
	}
	theme.SetSource(source)
}

// saveAppearance writes the validated appearance mode atomically into <home>/desktop/appearance.
func saveAppearance(home string, source mygo.ThemeSource) error {
	if _, ok := parseAppearance(string(source)); !ok {
		return fmt.Errorf("unsupported desktop appearance %q", source)
	}
	dir := filepath.Join(home, "desktop")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "appearance-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0644); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.WriteString(string(source) + "\n"); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, filepath.Join(dir, "appearance")); err != nil {
		return err
	}
	cleanup = false
	return nil
}
