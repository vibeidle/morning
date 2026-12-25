package desktop

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/egoist/mygo"
)

func TestMain(m *testing.M) {
	defaultProbe := os.Getenv("MORNING_WEB_DEFAULT_PROBE") == "1"
	draftSafetyProbe := os.Getenv("MORNING_WEB_DRAFT_SAFETY_PROBE") == "1"
	actionsProbe := os.Getenv("MORNING_WEB_ACTIONS_PROBE") == "1"
	historyProbe := os.Getenv("MORNING_WEB_HISTORY_PROBE") == "1"
	localeProbe := os.Getenv("MORNING_WEB_LOCALE_PROBE") == "1"
	viewMediaProbe := os.Getenv("MORNING_WEB_VIEW_MEDIA_PROBE") == "1"
	if !defaultProbe && !draftSafetyProbe && !actionsProbe && !historyProbe && !localeProbe && !viewMediaProbe && os.Getenv("MORNING_WEB_UPLOAD_PROBE") != "1" && os.Getenv("MORNING_WEB_PLUGIN_PROBE") != "1" {
		os.Exit(m.Run())
	}
	home, err := resolveProbeHome(os.Getenv("MORNING_HOME"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if err := os.Setenv("MORNING_HOME", home); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if defaultProbe {
		os.Exit(webDefaultProbeMain(m, home))
	}
	if draftSafetyProbe {
		os.Exit(webDraftSafetyProbeMain(m, home))
	}
	if actionsProbe {
		os.Exit(webActionsProbeMain(m, home))
	}
	if historyProbe {
		os.Exit(webPluginProbeMain(m, home, webHistoryProbeKey))
	}
	if os.Getenv("MORNING_WEB_PLUGIN_PROBE") == "1" || localeProbe {
		os.Exit(webPluginProbeMain(m, home, "987-ephemeral-plugin-fixture"))
	}
	if os.Getenv("MORNING_WEB_UPLOAD_PROBE") == "1" || viewMediaProbe {
		mygo.App.SetPath(mygo.PathUserData, filepath.Join(home, "desktop"))
		mygo.App.SetPath(mygo.PathCache, filepath.Join(home, "cache"))
	}
	go func() { os.Exit(m.Run()) }()
	if err := mygo.App.Run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func probeTemporaryRoot() string {
	if runtime.GOOS == "windows" {
		return os.TempDir()
	}
	return "/tmp"
}

func resolveProbeHome(home string) (string, error) {
	temporaryRoot := probeTemporaryRoot()
	unsafe := errors.New("refusing GUI probe home: use an existing directory under " + filepath.Join(temporaryRoot, "morning-*"))
	if home == "" {
		return "", unsafe
	}
	absTempRoot, err := filepath.Abs(temporaryRoot)
	if err != nil {
		return "", err
	}
	root, err := filepath.EvalSymlinks(absTempRoot)
	if err != nil {
		return "", err
	}
	underProbeRoot := func(path, root string) bool {
		relative, err := filepath.Rel(root, path)
		return err == nil && strings.HasPrefix(relative, "morning-")
	}
	path, err := filepath.Abs(home)
	if err != nil || !underProbeRoot(path, absTempRoot) && !underProbeRoot(path, root) {
		return "", unsafe
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || !underProbeRoot(resolved, root) {
		return "", unsafe
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", unsafe
	}
	return resolved, nil
}

func TestResolveProbeHome(t *testing.T) {
	tempRoot := probeTemporaryRoot()
	root, err := os.MkdirTemp(tempRoot, "morning-arbitrary-prefix-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	nested := filepath.Join(root, "nested", "state")
	if err := os.MkdirAll(nested, 0700); err != nil {
		t.Fatal(err)
	}
	other, err := os.MkdirTemp(tempRoot, "not-a-morning-probe-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(other) })
	insideAlias, outsideAlias := filepath.Join(root, "inside"), filepath.Join(root, "outside")
	if err := os.Symlink(nested, insideAlias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, outsideAlias); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	realNested, err := filepath.EvalSymlinks(nested)
	if err != nil {
		t.Fatal(err)
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ path, want string }{
		{root, filepath.Dir(filepath.Dir(realNested))}, {nested, realNested}, {insideAlias, realNested}, {realNested, realNested},
		{"", ""}, {other, ""}, {outsideAlias, ""}, {file, ""}, {filepath.Join(root, "absent"), ""}, {filepath.Join(userHome, ".morning"), ""},
	} {
		if got, err := resolveProbeHome(test.path); got != test.want || (err != nil) != (test.want == "") {
			t.Errorf("resolveProbeHome(%q) = %q, %v; want %q", test.path, got, err, test.want)
		}
	}
}
