package confm_test

import (
	stderrors "errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/vibeidle/morning/pkg/confm"
	"github.com/vibeidle/morning/pkg/errors"
)

// TestLoadPrecedenceAndSnapshot runs serially because it sets MORNING_TEST_CONFM_ORIGIN.
func TestLoadPrecedenceAndSnapshot(t *testing.T) {
	t.Setenv("MORNING_TEST_CONFM_ORIGIN", "process=value")
	t.Setenv("MORNING_TEST_CONFM_EMPTY", "")
	const onlyFile = "MORNING_TEST_CONFM_ONLY_FILE"
	if _, exists := os.LookupEnv(onlyFile); exists {
		t.Fatalf("test requires %s to be absent", onlyFile)
	}
	path := filepath.Join(t.TempDir(), ".env")
	content := []byte("MORNING_TEST_CONFM_ORIGIN=file\nMORNING_TEST_CONFM_EMPTY=file\n" + onlyFile + "='file value'\n")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	before := os.Environ()
	values, err := confm.ReadEnv(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := values.String("MORNING_TEST_CONFM_ORIGIN", "default"); got != "process=value" {
		t.Fatalf("precedence: %q", got)
	}
	if got, ok := values.Lookup("MORNING_TEST_CONFM_EMPTY"); !ok || got != "" {
		t.Fatalf("explicit empty lost: %q, %t", got, ok)
	}
	if got := values.String("MORNING_TEST_CONFM_EMPTY", "fallback"); got != "" {
		t.Fatalf("empty replaced with default: %q", got)
	}
	if got := values.String(onlyFile, "fallback"); got != "file value" {
		t.Fatalf("file value = %q", got)
	}
	if got := values.String("MORNING_TEST_CONFM_MISSING", "fallback"); got != "fallback" {
		t.Fatalf("default = %q", got)
	}
	if !slices.Equal(before, os.Environ()) {
		t.Fatal("process environment changed")
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(content) {
		t.Fatalf("file modified: %q, %v", after, err)
	}
	t.Setenv("MORNING_TEST_CONFM_ORIGIN", "later")
	if values.String("MORNING_TEST_CONFM_ORIGIN", "") != "process=value" {
		t.Fatal("snapshot changed with environment")
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if values.String(onlyFile, "") != "file value" {
				t.Error("concurrent lookup changed snapshot")
			}
		})
	}
	wg.Wait()
}

// TestDefaultAndExplicitPaths runs serially because it changes the working directory.
func TestDefaultAndExplicitPaths(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("MORNING_TEST_CONFM_ORIGIN", "process")
	values, err := confm.ReadEnv("")
	if err != nil || values.String("MORNING_TEST_CONFM_ORIGIN", "") != "process" {
		t.Fatalf("optional file: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("loader created files: %v, %v", entries, err)
	}
	_, err = confm.ReadEnv(filepath.Join(dir, "missing", ".env"))
	if !stderrors.Is(err, fs.ErrNotExist) {
		t.Fatalf("explicit path should fail with original IO cause: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "missing")); !stderrors.Is(err, fs.ErrNotExist) {
		t.Fatal("loader created directory")
	}
	if err := os.Mkdir(".env", 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := confm.ReadEnv(""); err == nil {
		t.Fatal("directory accepted as env file")
	}
}

// TestInvalidSyntaxDoesNotLeakSecrets runs serially because it changes the working directory.
func TestInvalidSyntaxDoesNotLeakSecrets(t *testing.T) {
	t.Chdir(t.TempDir())
	secret := "synthetic-secret-never-print"
	content := []byte("MORNING_TEST_CONFM_KEY=\"" + secret)
	if err := os.WriteFile(".env", content, 0o600); err != nil {
		t.Fatal(err)
	}
	before := os.Environ()
	values, err := confm.ReadEnv("")
	if err == nil || errors.Describe(err).Kind != errors.InvalidArgument {
		t.Fatalf("expected syntax failure: %v", err)
	}
	for e := err; e != nil; e = stderrors.Unwrap(e) {
		if strings.Contains(e.Error(), secret) {
			t.Fatal("secret in error chain")
		}
	}
	if _, ok := values.Lookup("MORNING_TEST_CONFM_KEY"); ok {
		t.Fatal("partial config returned on failure")
	}
	if !slices.Equal(before, os.Environ()) {
		t.Fatal("failed load changed environment")
	}
	after, err := os.ReadFile(".env")
	if err != nil || string(after) != string(content) {
		t.Fatal("failed load modified file")
	}
}

// TestBrokenSymlinkIsNotMissing runs serially because it changes the working directory.
func TestBrokenSymlinkIsNotMissing(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Symlink("missing.env", ".env"); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := confm.ReadEnv(""); err == nil {
		t.Fatal("broken symlink silently ignored")
	}
}

// TestDotenvSyntax runs serially because it sets MORNING_TEST_CONFM_A.
func TestDotenvSyntax(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	data := "# sample\nexport MORNING_TEST_CONFM_A=hello # comment\nMORNING_TEST_CONFM_B=\"${MORNING_TEST_CONFM_A} world\"\nMORNING_TEST_CONFM_C='${MORNING_TEST_CONFM_A}'\n"
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MORNING_TEST_CONFM_A", "override")
	values, err := confm.ReadEnv(path)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"A": "override", "B": "hello world", "C": "${MORNING_TEST_CONFM_A}"} {
		if got := values.String("MORNING_TEST_CONFM_"+key, ""); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
}
