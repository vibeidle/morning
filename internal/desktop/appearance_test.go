package desktop

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo"
	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/testutil"
)

type fakeTheme struct {
	source mygo.ThemeSource
}

func (a *fakeTheme) Source() mygo.ThemeSource       { return a.source }
func (a *fakeTheme) SetSource(src mygo.ThemeSource) { a.source = src }

func TestAppearanceDefault(t *testing.T) {
	t.Parallel()
	for _, stored := range []string{"", "unknown", "light\n", "dark\n", "system\n"} {
		home := t.TempDir()
		if stored != "" {
			if err := os.MkdirAll(filepath.Join(home, "desktop"), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, "desktop", "appearance"), []byte(stored), 0600); err != nil {
				t.Fatal(err)
			}
		}
		theme := &fakeTheme{}
		loadAppearance(home, theme, zerolog.Nop())
		want := mygo.ThemeSystem
		switch stored {
		case "light\n":
			want = mygo.ThemeLight
		case "dark\n":
			want = mygo.ThemeDark
		}
		if theme.Source() != want {
			t.Fatalf("saved %q resolves to %q, want %q", stored, theme.Source(), want)
		}
	}
}

// TestAppearanceReadFailure uses a directory in place of the file so reads fail even as root.
func TestAppearanceReadFailure(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "desktop", "appearance"), 0755); err != nil {
		t.Fatal(err)
	}
	theme := &fakeTheme{source: mygo.ThemeDark}
	loadAppearance(home, theme, zerolog.Nop())
	if theme.Source() != mygo.ThemeSystem {
		t.Fatalf("unreadable appearance resolved to %q, want %q", theme.Source(), mygo.ThemeSystem)
	}
}

func TestSaveAppearanceAtomicRoundTrip(t *testing.T) {
	t.Parallel()
	refRoot := t.TempDir()
	refDir := filepath.Join(refRoot, "dir")
	if err := os.Mkdir(refDir, 0755); err != nil {
		t.Fatal(err)
	}
	wantDirInfo, err := os.Stat(refDir)
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	for _, want := range []mygo.ThemeSource{mygo.ThemeDark, mygo.ThemeLight, mygo.ThemeSystem} {
		if err := saveAppearance(home, want); err != nil {
			t.Fatalf("saveAppearance(%q): %v", want, err)
		}
		dirInfo, err := os.Stat(filepath.Join(home, "desktop"))
		if err != nil {
			t.Fatalf("stat desktop dir: %v", err)
		}
		if dirInfo.Mode().Perm() != wantDirInfo.Mode().Perm() {
			t.Fatalf("desktop dir mode = %04o, want %04o", dirInfo.Mode().Perm(), wantDirInfo.Mode().Perm())
		}
		path := filepath.Join(home, "desktop", "appearance")
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat appearance: %v", err)
		}
		wantFilePerm := testutil.DefaultPermissions(0o644)
		if info.Mode().Perm() != wantFilePerm {
			t.Fatalf("appearance mode = %04o, want %04o", info.Mode().Perm(), wantFilePerm)
		}
		theme := &fakeTheme{}
		loadAppearance(home, theme, zerolog.Nop())
		if theme.Source() != want {
			t.Fatalf("loaded appearance = %q, want %q", theme.Source(), want)
		}
	}
	if err := saveAppearance(home, mygo.ThemeSource("invalid")); err == nil {
		t.Fatal("saveAppearance accepted invalid theme source")
	}
}

func TestWindowBackgroundColor(t *testing.T) {
	t.Parallel()
	if got := windowBackgroundColor(mygo.ThemeLight); got != "#ffffff" {
		t.Fatalf("light background = %q, want #ffffff", got)
	}
	if got := windowBackgroundColor(mygo.ThemeDark); got != "#19191b" {
		t.Fatalf("dark background = %q, want #19191b", got)
	}
	if got := windowBackgroundColor(mygo.ThemeSystem); got != "light-dark(#ffffff, #19191b)" {
		t.Fatalf("system background = %q, want light-dark(#ffffff, #19191b)", got)
	}
}
