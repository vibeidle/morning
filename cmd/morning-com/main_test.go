package main

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestResolveTargetFromBytes(t *testing.T) {
	t.Parallel()
	dir := filepath.Join("C:", "Tools", "morning")
	self := filepath.Join(dir, "morning.com")

	if got, want := resolveTargetFromBytes(self, nil), filepath.Join(dir, "morning.exe"); got != want {
		t.Fatalf("fallback target = %q, want %q", got, want)
	}
	tail := append([]byte("PE-bytes"), []byte("\x00morning-custom.exe\x00morning-com-target")...)
	if got, want := resolveTargetFromBytes(self, tail), filepath.Join(dir, "morning-custom.exe"); got != want {
		t.Fatalf("marker target = %q, want %q", got, want)
	}
	badTail := []byte("\x00..\\evil.exe\x00morning-com-target")
	if got, want := resolveTargetFromBytes(self, badTail), filepath.Join(dir, "morning.exe"); got != want {
		t.Fatalf("path traversal marker = %q, want fallback %q", got, want)
	}
}

func TestExtractArgsTail(t *testing.T) {
	t.Parallel()
	cases := []struct {
		raw  string
		want string
	}{
		{raw: `morning.com`, want: ""},
		{raw: `"C:\Program Files\morning\morning.com"`, want: ""},
		{raw: `"C:\Program Files\morning\morning.com"   `, want: ""},
		{raw: `"C:\Program Files\morning\morning.com" version --all`, want: `version --all`},
		{raw: `morning.com session list --query "hello world"`, want: `session list --query "hello world"`},
		{raw: `  morning.com ""`, want: `""`},
	}
	for _, tc := range cases {
		if got := extractArgsTail(tc.raw); got != tc.want {
			t.Errorf("extractArgsTail(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestBuildChildCommandLineAndEnv(t *testing.T) {
	t.Parallel()
	if got, want := buildChildCommandLine(`C:\Users\Alice Smith\morning.exe`, `server status --json`), `"C:\Users\Alice Smith\morning.exe" server status --json`; got != want {
		t.Fatalf("command line = %q, want %q", got, want)
	}
	if got, want := buildChildCommandLine(`C:\morning\morning.exe`, ""), `C:\morning\morning.exe`; got != want {
		t.Fatalf("no-arg command line = %q, want %q", got, want)
	}
	env := withMorningComEnv([]string{"PATH=C:\\Windows", "morning_com=0", "FOO=bar"})
	want := []string{"PATH=C:\\Windows", "FOO=bar", "MORNING_COM=1"}
	if !slices.Equal(env, want) {
		t.Fatalf("env = %v, want %v", env, want)
	}
	block := createUnicodeEnvBlock([]string{"A=1", "B=2"})
	if len(block) < 2 || block[len(block)-1] != 0 || block[len(block)-2] != 0 {
		t.Fatalf("unicode env block must be double-NUL terminated: %v", block)
	}
}
