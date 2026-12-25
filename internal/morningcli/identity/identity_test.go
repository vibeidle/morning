package identity

import (
	"context"
	stderrors "errors"
	"os"
	"strings"
	"testing"

	"github.com/vibeidle/morning/pkg/errors"
)

func sources(username, hostname string) Sources {
	return Sources{
		Username: func() (string, error) { return username, nil },
		Hostname: func(context.Context) (string, error) { return hostname, nil },
	}
}

func TestResolve(t *testing.T) {
	t.Parallel()
	longHost := strings.Repeat("h", 123)
	exact := strings.Repeat("a", 128)
	tests := []struct {
		name     string
		src      Sources
		override *string
		want     string
		wantErr  bool
	}{
		{name: "default", src: sources("alice", "MacBook-Pro"), want: "alice@MacBook-Pro"},
		{name: "case preserved", src: sources("Alice", "MacBook-Pro.local"), want: "Alice@MacBook-Pro.local"},
		{name: "override wins", src: sources("alice", "MacBook-Pro"), override: new("build@runner"), want: "build@runner"},
		{name: "empty override uses default", src: sources("alice", "MacBook-Pro"), override: new(""), want: "alice@MacBook-Pro"},
		{name: "override exact limit", override: new(exact), want: exact},
		{name: "override too long", override: new(exact + "a"), wantErr: true},
		{name: "override with backslash", override: new(`DOMAIN\user@host`), wantErr: true},
		{name: "override with NUL", override: new("a\x00b"), wantErr: true},
		{name: "override blank", override: new("   "), wantErr: true},
		{name: "computed too long", src: sources("alice", longHost), wantErr: true},
		{name: "computed with backslash", src: sources(`DOMAIN\user`, "host"), wantErr: true},
		{name: "windows normalized default resolution", src: sources(normalizeUsername("windows", `DOMAIN\user`), "DESKTOP-1"), want: "user@DESKTOP-1"},
		{name: "missing at sign but valid", src: sources("alice", ""), wantErr: false, want: "alice@"},
		{
			name: "username read fails",
			src: Sources{
				Username: func() (string, error) { return "", stderrors.New("no user") },
				Hostname: func(context.Context) (string, error) { return "host", nil },
			},
			wantErr: true,
		},
		{
			name: "hostname read fails",
			src: Sources{
				Username: func() (string, error) { return "alice", nil },
				Hostname: func(context.Context) (string, error) { return "", stderrors.New("no host") },
			},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Resolve(context.Background(), tt.src, tt.override)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("Resolve() = %q, want error", got)
				}
				report := errors.Describe(err)
				if report == nil || !strings.Contains(report.Hint, "MORNING_AGENT_SESSION_ACCOUNT_ID") {
					t.Fatalf("Resolve() error hint = %+v, want MORNING_AGENT_SESSION_ACCOUNT_ID", report)
				}
				return
			}
			if err != nil {
				t.Fatalf("Resolve() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("Resolve() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestNormalizeUsername(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		goos     string
		username string
		want     string
	}{
		{name: "windows domain user", goos: "windows", username: `DESKTOP-ABC\alex`, want: "alex"},
		{name: "windows plain user", goos: "windows", username: "alex", want: "alex"},
		{name: "windows azure ad user with space", goos: "windows", username: `AzureAD\First Last`, want: "First Last"},
		{name: "windows trailing backslash", goos: "windows", username: `DOMAIN\`, want: ""},
		{name: "windows multiple backslashes", goos: "windows", username: `A\B\alex`, want: "alex"},
		{name: "linux preserves backslash", goos: "linux", username: `DOMAIN\user`, want: `DOMAIN\user`},
		{name: "darwin preserves backslash", goos: "darwin", username: `DOMAIN\user`, want: `DOMAIN\user`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := normalizeUsername(tt.goos, tt.username); got != tt.want {
				t.Fatalf("normalizeUsername(%q, %q) = %q, want %q", tt.goos, tt.username, got, tt.want)
			}
		})
	}
}

func TestHostnameWindows(t *testing.T) {
	t.Parallel()
	want, err := os.Hostname()
	if err != nil || want == "" {
		t.Fatalf("os.Hostname() = %q, %v", want, err)
	}
	got, err := hostnameForOS(t.Context(), "windows")
	if err != nil {
		t.Fatalf("hostnameForOS(windows) error = %v", err)
	}
	if got != want {
		t.Fatalf("hostnameForOS(windows) = %q, want %q", got, want)
	}
}
