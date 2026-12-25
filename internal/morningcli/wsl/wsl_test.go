package wsl

import (
	"context"
	"encoding/binary"
	stderrors "errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/vibeidle/morning/pkg/errors"
)

func TestUNCPathAndDistroParsing(t *testing.T) {
	t.Parallel()
	tests := []struct {
		path   string
		want   string
		wantOK bool
	}{
		{path: `\\wsl.localhost\Debian\home\alice\.claude`, want: "Debian", wantOK: true},
		{path: `\\WSL.LOCALHOST\Ubuntu-24.04\home\u`, want: "Ubuntu-24.04", wantOK: true},
		{path: `\\wsl$\Debian\home\alice`, want: "Debian", wantOK: true},
		{path: `\\WSL$\Alpine`, want: "Alpine", wantOK: true},
		{path: `//wsl.localhost/Debian/home/alice`, want: "Debian", wantOK: true},
		{path: `//wsl$/Ubuntu/home/u`, want: "Ubuntu", wantOK: true},
		{path: `\\wsl.localhost\`, want: "", wantOK: false},
		{path: `\\wsl$\..`, want: "", wantOK: false},
		{path: `\\server\share\file`, want: "", wantOK: false},
		{path: `C:\Users\alice\.claude`, want: "", wantOK: false},
		{path: `/home/alice/.claude`, want: "", wantOK: false},
		{path: ``, want: "", wantOK: false},
	}
	for _, tt := range tests {
		got, ok := DistroFromUNCPath(tt.path)
		if ok != tt.wantOK || got != tt.want {
			t.Fatalf("DistroFromUNCPath(%q) = (%q, %v), want (%q, %v)", tt.path, got, ok, tt.want, tt.wantOK)
		}
		if IsUNCPath(tt.path) != tt.wantOK {
			t.Fatalf("IsUNCPath(%q) = %v, want %v", tt.path, IsUNCPath(tt.path), tt.wantOK)
		}
	}
}

func TestSanitizeDistro(t *testing.T) {
	t.Parallel()
	for _, clean := range []string{"Debian", "Ubuntu-24.04", "my-distro.1", "Dev"} {
		if got := SanitizeDistro(clean); got != clean {
			t.Fatalf("SanitizeDistro(%q) = %q, want unchanged %q", clean, got, clean)
		}
	}
	for _, empty := range []string{"", "...", "---", "  "} {
		if got := SanitizeDistro(empty); got != "" {
			t.Fatalf("SanitizeDistro(%q) = %q, want empty", empty, got)
		}
	}
	if got1, got2 := SanitizeDistro("_"), SanitizeDistro("__"); got1 == "" || got2 == "" || got1 == got2 {
		t.Fatalf("SanitizeDistro(_) = %q, SanitizeDistro(__) = %q, want non-empty distinct slugs", got1, got2)
	}
	if got := SanitizeDistro("中文发行版"); got == "" || !strings.HasPrefix(got, "wsl_") {
		t.Fatalf("SanitizeDistro(中文发行版) = %q, want wsl_<hash>", got)
	}
	devPlain := SanitizeDistro("Dev")
	devDash := SanitizeDistro("Dev-")
	if devPlain == devDash || devDash == "" {
		t.Fatalf("collision between Dev (%q) and Dev- (%q)", devPlain, devDash)
	}
	if reSanitized := SanitizeDistro(devDash); reSanitized == devDash {
		t.Fatalf("collision between Dev- and literal %q: both mapped to %q", devDash, reSanitized)
	}
	ubuntuSpace := SanitizeDistro("Ubuntu 24.04")
	if ubuntuSpace == SanitizeDistro("Ubuntu-24.04") || !strings.Contains(ubuntuSpace, "_") {
		t.Fatalf("SanitizeDistro(Ubuntu 24.04) = %q, want distinct hashed slug", ubuntuSpace)
	}
	for _, raw := range []string{"Ubuntu 24.04:LTS", `../bad\name/here--`, "a..b", "Dev-", "my_distro.1"} {
		got := SanitizeDistro(raw)
		if got == "" || strings.ContainsAny(got, `/\: `) || strings.Contains(got, "..") {
			t.Fatalf("SanitizeDistro(%q) = %q is not path/URI-safe", raw, got)
		}
		if got != SanitizeDistro(raw) {
			t.Fatalf("SanitizeDistro(%q) is not deterministic", raw)
		}
	}
}

func TestLinuxPathToUNC(t *testing.T) {
	t.Parallel()
	tests := []struct {
		distro string
		path   string
		want   string
		wantOK bool
	}{
		{distro: "Debian", path: "/home/alice/.claude", want: `\\wsl.localhost\Debian\home\alice\.claude`, wantOK: true},
		{distro: "Ubuntu-24.04", path: "/home/u/.pi/agent/sessions/", want: `\\wsl.localhost\Ubuntu-24.04\home\u\.pi\agent\sessions`, wantOK: true},
		{distro: "Debian", path: "/mnt/c/Users/alice/.claude", want: "", wantOK: false},
		{distro: "Debian", path: "/mnt", want: "", wantOK: false},
		{distro: "Debian", path: "relative/path", want: "", wantOK: false},
		{distro: "", path: "/home/alice/.claude", want: "", wantOK: false},
	}
	for _, tt := range tests {
		got, ok := LinuxPathToUNC(tt.distro, tt.path)
		if ok != tt.wantOK || got != tt.want {
			t.Fatalf("LinuxPathToUNC(%q, %q) = (%q, %v), want (%q, %v)", tt.distro, tt.path, got, ok, tt.want, tt.wantOK)
		}
	}
}

func encodeUTF16LE(s string, bom bool) []byte {
	units := utf16.Encode([]rune(s))
	offset := 0
	if bom {
		offset = 2
	}
	buf := make([]byte, offset+len(units)*2)
	if bom {
		buf[0], buf[1] = 0xFF, 0xFE
	}
	for i, u := range units {
		binary.LittleEndian.PutUint16(buf[offset+i*2:], u)
	}
	return buf
}

func TestDecodeWSLOutput(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		raw  []byte
		want string
	}{
		{name: "utf8 crlf", raw: []byte("Debian\r\nUbuntu-24.04\r\n"), want: "Debian\nUbuntu-24.04\n"},
		{name: "utf8 bom", raw: append([]byte{0xEF, 0xBB, 0xBF}, []byte("Debian\r\n")...), want: "Debian\n"},
		{name: "utf16le no bom", raw: encodeUTF16LE("Debian\r\nUbuntu\r\n", false), want: "Debian\nUbuntu\n"},
		{name: "utf16le with bom", raw: encodeUTF16LE("Debian\r\n", true), want: "Debian\n"},
		{name: "bare cr", raw: []byte("Debian\rUbuntu"), want: "Debian\nUbuntu"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := DecodeWSLOutput(tt.raw); got != tt.want {
				t.Fatalf("DecodeWSLOutput() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestParseRunningDistros(t *testing.T) {
	t.Parallel()
	raw := "\n  Debian \n docker-desktop\nDOCKER-DESKTOP-DATA\nUbuntu-24.04\ndebian\n\nAlpine\n"
	got := ParseRunningDistros(raw)
	want := []string{"Debian", "Ubuntu-24.04", "Alpine"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseRunningDistros() = %v, want %v", got, want)
	}
}

func TestParseInspectOutput(t *testing.T) {
	t.Parallel()
	raw := "USER=alice\nHOME=/home/alice\nROOT:claude=/home/alice/.claude\nROOT:codex=/mnt/c/Users/alice/.codex\nROOT:pi=/home/alice/.pi/agent/sessions\nROOT:opencode=/home/alice/.local/share/opencode\n"
	got := parseInspectOutput("Debian", raw)
	if got.Name != "Debian" || got.User != "alice" || got.Home != "/home/alice" {
		t.Fatalf("info header = %+v", got)
	}
	wantRoots := map[string]string{
		"claude": `\\wsl.localhost\Debian\home\alice\.claude`,
		"pi":     `\\wsl.localhost\Debian\home\alice\.pi\agent\sessions`,
	}
	if !reflect.DeepEqual(got.Roots, wantRoots) {
		t.Fatalf("info.Roots = %v, want %v", got.Roots, wantRoots)
	}
}

func TestRunningGateCachesAndTransitions(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	currentTime := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	running := []string{"Debian"}
	var listErr error
	gate := runningGateWithNow("Debian", func(context.Context) ([]string, error) {
		calls.Add(1)
		return running, listErr
	}, 5*time.Second, func() time.Time { return currentTime })

	if err := gate(t.Context()); err != nil {
		t.Fatalf("running distro error = %v", err)
	}
	if err := gate(t.Context()); err != nil {
		t.Fatalf("cached running distro error = %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("listRunning calls = %d, want 1 (cached)", calls.Load())
	}

	currentTime = currentTime.Add(6 * time.Second)
	running = nil
	if err := gate(t.Context()); !errors.Is(err, errors.ErrUnavailable) {
		t.Fatalf("stopped distro error = %v, want ErrUnavailable", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("listRunning calls = %d, want 2", calls.Load())
	}

	running = []string{"Debian"}
	if err := gate(t.Context()); !errors.Is(err, errors.ErrUnavailable) {
		t.Fatalf("cached stopped distro error = %v, want ErrUnavailable", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("listRunning calls = %d, want 2 (cached stopped)", calls.Load())
	}

	currentTime = currentTime.Add(6 * time.Second)
	listErr = stderrors.New("transient wsl failure")
	if err := gate(t.Context()); !errors.Is(err, errors.ErrUnavailable) {
		t.Fatalf("transient error = %v, want ErrUnavailable", err)
	}
	listErr = nil
	if err := gate(t.Context()); err != nil {
		t.Fatalf("recovery after transient error = %v, want nil (transient error must not poison cache)", err)
	}
}
