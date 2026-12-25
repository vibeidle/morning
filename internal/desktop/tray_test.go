package desktop

import (
	"bytes"
	"image/png"
	"strings"
	"testing"

	"github.com/egoist/mygo"

	"github.com/vibeidle/morning/pkg/errors"
)

func TestTrayOptionsEmbedsRetinaTemplateIcon(t *testing.T) {
	t.Parallel()
	menu := mygo.NewMenu(nil)
	opts := trayOptions(menu)
	if opts.ID != "morning" || opts.ToolTip != "morning" {
		t.Fatalf("unexpected tray identity: id=%q tooltip=%q", opts.ID, opts.ToolTip)
	}
	if opts.Title != "" {
		t.Fatalf("tray Title must be empty when using a template icon, got %q", opts.Title)
	}
	if !opts.IconIsTemplate {
		t.Fatal("tray IconIsTemplate must be true for macOS/system theme tinting")
	}
	if opts.Menu != menu {
		t.Fatal("tray Menu was not preserved")
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(opts.Icon))
	if err != nil {
		t.Fatalf("embedded tray icon is not a valid PNG: %v", err)
	}
	if cfg.Width != 32 || cfg.Height != 32 {
		t.Fatalf("embedded tray icon dimensions = %dx%d, want 32x32", cfg.Width, cfg.Height)
	}
}

func TestTrayOperationFailureKeepsConnection(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{"Could not bind the HTTP listener", "Cannot change Agent session collection"} {
		t.Run(reason, func(t *testing.T) {
			checked, reported := true, ""
			err := finishTrayOperation(errors.ErrUnavailable.New(reason), func(err error) {
				reported = errors.Describe(err).Detail
			}, func() error {
				checked = false
				return nil
			})
			if err != nil {
				t.Fatalf("operation rejection would disconnect the desktop and show the error page: %v", err)
			}
			if checked || !strings.Contains(reported, reason) {
				t.Fatalf("tray must report the reason and restore actual state: checked=%v, reason=%q", checked, reported)
			}
		})
	}
}

func TestTrayOperationConnectionFailure(t *testing.T) {
	t.Parallel()
	lost := errors.ErrUnavailable.New("Connection lost")
	err := finishTrayOperation(nil, func(error) { t.Error("successful operation reported a failure") }, func() error { return lost })
	if !errors.Is(err, lost) {
		t.Fatalf("failed state refresh must still reach the connection error page: %v", err)
	}
}
