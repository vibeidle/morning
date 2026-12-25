package update

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vibeidle/morning/internal/testutil"
)

func TestBinaryUpdate(t *testing.T) {
	t.Parallel()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, other, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte("synthetic executable B\n")
	sum := sha256.Sum256(payload)
	originalSums := fmt.Sprintf("# morning v1.2.0\n%x  morning_windows_amd64.exe\n", sum)
	for _, tc := range []struct{ name, want string }{
		{"valid", ""}, {"wrong key", "signature"}, {"tampered sums", "signature"}, {"tampered binary", "checksum"}, {"truncated binary", "truncated"}, {"replayed list", "version mismatch"}, {"HTTP failure", "HTTP 503"}, {"rate limit", "rate limit exceeded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			exe := filepath.Join(dir, "morning.exe")
			old := []byte("synthetic executable A\n")
			if err := os.WriteFile(exe, old, 0755); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(dir, "link")
			if err := os.Symlink(exe, link); err != nil {
				t.Fatal(err)
			}
			target, err := Resolve("v1.1.0", link, "windows", "amd64", false)
			if err != nil {
				t.Fatal(err)
			}
			sums := []byte(originalSums)
			signer := key
			if tc.name == "wrong key" {
				signer = other
			}
			if tc.name == "replayed list" {
				sums = []byte(strings.ReplaceAll(originalSums, "v1.2.0", "v1.0.0"))
			}
			digest := sha256.Sum256(sums)
			signature := base64.StdEncoding.EncodeToString(ed25519.Sign(signer, digest[:]))
			if tc.name == "tampered sums" {
				sums = append(sums, 'x')
			}
			served := bytes.Clone(payload)
			if tc.name == "tampered binary" {
				served[0] = 'X'
			}
			if tc.name == "truncated binary" {
				served = served[:3]
			}
			var downloads atomic.Int32
			var base string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if ua := r.Header.Get("User-Agent"); ua != "morning/v1.1.0" {
					t.Errorf("User-Agent = %q, want morning/v1.1.0", ua)
				}
				switch r.URL.Path {
				case "/latest":
					assets := []map[string]any{}
					for name, data := range map[string][]byte{"SHA256SUMS": sums, "SHA256SUMS.sig": []byte(signature), "morning_windows_amd64.exe": payload} {
						assets = append(assets, map[string]any{"name": name, "browser_download_url": base + "/" + name, "size": len(data)})
					}
					if err := json.MarshalWrite(w, map[string]any{"tag_name": "v1.2.0", "assets": assets}); err != nil {
						t.Error(err)
					}
				case "/SHA256SUMS":
					downloads.Add(1)
					w.Write(sums)
				case "/SHA256SUMS.sig":
					w.Write([]byte(signature))
				case "/morning_windows_amd64.exe":
					if tc.name == "HTTP failure" {
						w.WriteHeader(503)
						return
					}
					if tc.name == "rate limit" {
						w.Header().Set("X-RateLimit-Remaining", "0")
						w.WriteHeader(http.StatusForbidden)
						return
					}
					w.Write(served)
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			base = server.URL
			client := &Client{HTTP: server.Client(), URL: base + "/latest", Key: base64.StdEncoding.EncodeToString(pub), Version: "v1.1.0", OS: "windows", Arch: "amd64"}
			release, err := client.Check(t.Context())
			if err != nil || release == nil || release.Version != "v1.2.0" {
				t.Fatalf("check: %+v, %v", release, err)
			}
			unchanged := func() {
				t.Helper()
				b, err := os.ReadFile(exe)
				if err != nil || !bytes.Equal(b, old) {
					t.Fatalf("installed binary changed: %q %v", b, err)
				}
			}
			unchanged()
			if downloads.Load() != 0 {
				t.Fatal("check downloaded payload")
			}
			var opened *os.File
			if tc.name == "valid" && runtime.GOOS != "windows" {
				opened, err = os.Open(exe)
				if err != nil {
					t.Fatal(err)
				}
				defer opened.Close()
			}
			err = client.Install(t.Context(), release, target)
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("install error=%v want %s", err, tc.want)
				}
				unchanged()
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if opened != nil {
					observed := make([]byte, len(old))
					if _, readErr := opened.ReadAt(observed, 0); readErr != nil || !bytes.Equal(observed, old) {
						t.Fatalf("previously opened executable changed during replacement: %q %v", observed, readErr)
					}
				}
				b, err := os.ReadFile(exe)
				if err != nil || !bytes.Equal(b, payload) {
					t.Fatalf("installed=%q %v", b, err)
				}
			}
			info, err := os.Lstat(link)
			if err != nil || info.Mode()&os.ModeSymlink == 0 {
				t.Fatal("PATH symlink replaced")
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 2 {
				t.Fatalf("leftovers: %v", entries)
			}
		})
	}
}

func TestUpdateRefusals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		version, goos, goarch string
		container             bool
		want                  string
	}{
		{"(dev)", "darwin", "arm64", false, "source"},
		{"v1.0.0", "linux", "amd64", true, "container"},
	} {
		_, err := Resolve(tc.version, "/must/not/be/read", tc.goos, tc.goarch, tc.container)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("refusal=%v want %s", err, tc.want)
		}
	}
	dir := t.TempDir()
	bareExe := filepath.Join(dir, "morning")
	if err := os.WriteFile(bareExe, []byte("old"), 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := Resolve("v1.0.0", bareExe, "darwin", "arm64", false); err == nil || !strings.Contains(err.Error(), "morning.app") {
		t.Fatalf("bare darwin refusal=%v", err)
	}
	if _, err := Resolve("v1.0.0", bareExe, "darwin", "amd64", false); err == nil || !strings.Contains(err.Error(), "Apple Silicon") {
		t.Fatalf("darwin amd64 refusal=%v", err)
	}
	if _, err := Resolve("v1.0.0", bareExe, "linux", "amd64", false); err == nil || !strings.Contains(err.Error(), "Docker") {
		t.Fatalf("bare linux refusal=%v", err)
	}
	if _, err := Resolve("v1.0.0", bareExe, "windows", "arm64", false); err == nil || !strings.Contains(err.Error(), "amd64") {
		t.Fatalf("windows arm64 refusal=%v", err)
	}

	roDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bundleExe := filepath.Join(roDir, "morning.app", "Contents", "MacOS", "morning")
	if err := os.MkdirAll(filepath.Dir(bundleExe), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bundleExe, []byte("old"), 0755); err != nil {
		t.Fatal(err)
	}
	if target, err := Resolve("v1.0.0", bundleExe, "darwin", "arm64", false); err != nil || target.Bundle != filepath.Join(roDir, "morning.app") {
		t.Fatalf("writable darwin arm64 bundle = (%+v, %v)", target, err)
	}
	testutil.DenyWrite(t, roDir)
	if _, err := Resolve("v1.0.0", bundleExe, "darwin", "arm64", false); err == nil || !strings.Contains(err.Error(), roDir) {
		t.Fatalf("read-only refusal=%v", err)
	}
}

func TestWindowsResolveManagedAndInstall(t *testing.T) {
	t.Parallel()
	managedDir := t.TempDir()
	managedExe := filepath.Join(managedDir, "morning.exe")
	if err := os.WriteFile(managedExe, []byte("old"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(managedDir, managedMarkerFile), []byte("scoop update morning\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Resolve("v1.0.0", managedExe, "windows", "amd64", false); err == nil || !strings.Contains(err.Error(), "scoop update morning") {
		t.Fatalf("managed refusal = %v, want scoop command", err)
	}
	if err := os.WriteFile(filepath.Join(managedDir, managedMarkerFile), []byte("  \n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Resolve("v1.0.0", managedExe, "windows", "amd64", false); err == nil || !strings.Contains(err.Error(), "managed externally") {
		t.Fatalf("empty managed refusal = %v, want generic managed message", err)
	}

	winDir := t.TempDir()
	winExe := filepath.Join(winDir, "morning.exe")
	if err := os.WriteFile(winExe, []byte("old-win-exe"), 0755); err != nil {
		t.Fatal(err)
	}
	target, err := Resolve("v1.0.0", winExe, "windows", "amd64", false)
	if err != nil {
		t.Fatalf("Resolve(windows) failed: %v", err)
	}
	if target.Bundle != "" || filepath.Base(target.Executable) != "morning.exe" {
		t.Fatalf("unexpected Windows target: %+v", target)
	}

	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte("new-win-exe-bytes")
	sum := sha256.Sum256(payload)
	sums := fmt.Appendf(nil, "# morning v1.2.0\n%x  morning_windows_amd64.exe\n", sum)
	digest := sha256.Sum256(sums)
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(key, digest[:]))
	var base string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest":
			assets := []map[string]any{
				{"name": "SHA256SUMS", "browser_download_url": base + "/SHA256SUMS", "size": len(sums)},
				{"name": "SHA256SUMS.sig", "browser_download_url": base + "/SHA256SUMS.sig", "size": len(sig)},
				{"name": "morning_windows_amd64.exe", "browser_download_url": base + "/morning_windows_amd64.exe", "size": len(payload)},
			}
			if err := json.MarshalWrite(w, map[string]any{"tag_name": "v1.2.0", "assets": assets}); err != nil {
				t.Error(err)
			}
		case "/SHA256SUMS":
			_, _ = w.Write(sums)
		case "/SHA256SUMS.sig":
			_, _ = w.Write([]byte(sig))
		case "/morning_windows_amd64.exe":
			_, _ = w.Write(payload)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	base = server.URL
	client := &Client{HTTP: server.Client(), URL: base + "/latest", Key: base64.StdEncoding.EncodeToString(pub), Version: "v1.0.0", OS: "windows", Arch: "amd64"}
	rel, err := client.Check(t.Context())
	if err != nil || rel == nil || rel.Version != "v1.2.0" {
		t.Fatalf("windows check: %+v %v", rel, err)
	}
	if err := client.Install(t.Context(), rel, target); err != nil {
		t.Fatalf("windows install: %v", err)
	}
	got, err := os.ReadFile(target.Executable)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("installed windows binary = %q, %v", got, err)
	}
}

func TestCompanionPathAndSettleHelpers(t *testing.T) {
	t.Parallel()
	launcher := []byte("synthetic-com-launcher")

	normalDir := t.TempDir()
	normalExe := filepath.Join(normalDir, "morning.exe")
	if err := os.WriteFile(normalExe, []byte("exe"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := ensureCompanionWithLauncher(normalExe, launcher, nil); err != nil {
		t.Fatalf("ensureCompanion normal: %v", err)
	}
	comPath := filepath.Join(normalDir, "morning.com")
	gotCom, err := os.ReadFile(comPath)
	if err != nil || !bytes.Equal(gotCom, launcher) {
		t.Fatalf("morning.com = %q, %v", gotCom, err)
	}
	if err := ensureCompanionWithLauncher(normalExe, launcher, nil); err != nil {
		t.Fatalf("idempotent ensureCompanion: %v", err)
	}

	customDir := t.TempDir()
	customExe := filepath.Join(customDir, "morning-beta.exe")
	if err := os.WriteFile(customExe, []byte("exe"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := ensureCompanionWithLauncher(customExe, launcher, nil); err != nil {
		t.Fatalf("ensureCompanion custom: %v", err)
	}
	gotCustom, err := os.ReadFile(filepath.Join(customDir, "morning.com"))
	wantCustom := append(bytes.Clone(launcher), []byte("\x00morning-beta.exe\x00morning-com-target")...)
	if err != nil || !bytes.Equal(gotCustom, wantCustom) {
		t.Fatalf("custom morning.com = %q, want %q, err=%v", gotCustom, wantCustom, err)
	}

	downloadsDir := t.TempDir()
	dlExe := filepath.Join(downloadsDir, "morning_windows_amd64.exe")
	if err := os.WriteFile(dlExe, []byte("exe"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := ensureCompanionWithLauncher(dlExe, launcher, []string{downloadsDir}); err != nil {
		t.Fatalf("downloads skip: %v", err)
	}
	if _, err := os.Stat(filepath.Join(downloadsDir, "morning.com")); !os.IsNotExist(err) {
		t.Fatalf("should not create morning.com inside Downloads when missing: %v", err)
	}
	if err := os.WriteFile(filepath.Join(downloadsDir, "morning.com"), []byte("stale"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := ensureCompanionWithLauncher(dlExe, launcher, []string{downloadsDir}); err != nil {
		t.Fatalf("downloads refresh existing: %v", err)
	}
	refreshed, err := os.ReadFile(filepath.Join(downloadsDir, "morning.com"))
	if err != nil || bytes.Equal(refreshed, []byte("stale")) {
		t.Fatalf("existing morning.com in Downloads was not refreshed: %q %v", refreshed, err)
	}

	if err := os.WriteFile(filepath.Join(normalDir, managedMarkerFile), []byte("scoop update morning"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := ensureCompanionWithLauncher(normalExe, []byte("different"), nil); err != nil {
		t.Fatalf("managed skip: %v", err)
	}
	stillOld, err := os.ReadFile(comPath)
	if err != nil || !bytes.Equal(stillOld, launcher) {
		t.Fatalf("managed dir modified morning.com: %q", stillOld)
	}

	asideDir := t.TempDir()
	asideTarget := filepath.Join(asideDir, "morning.exe")
	firstAside := uniqueAsidePath(asideTarget, 42)
	if filepath.Base(firstAside) != ".morning.exe.old-42" {
		t.Fatalf("firstAside = %q", firstAside)
	}
	if err := os.WriteFile(firstAside, []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}
	secondAside := uniqueAsidePath(asideTarget, 42)
	if filepath.Base(secondAside) != ".morning.exe.old-42-1" {
		t.Fatalf("secondAside = %q", secondAside)
	}
	cleanupStaleAside(asideTarget)
	if _, err := os.Stat(firstAside); !os.IsNotExist(err) {
		t.Fatalf("cleanupStaleAside did not remove %s", firstAside)
	}

	updated, changed := appendPathEntry(`C:\Windows;C:\Tools\`, `C:\Tools`)
	if changed || updated != `C:\Windows;C:\Tools\` {
		t.Fatalf("dedup appendPathEntry = (%q, %v)", updated, changed)
	}
	updated, changed = appendPathEntry(`C:\Windows`, `C:\Users\me\AppData\Local\Programs\morning`)
	if !changed || updated != `C:\Windows;C:\Users\me\AppData\Local\Programs\morning` {
		t.Fatalf("appendPathEntry = (%q, %v)", updated, changed)
	}
	removed, changed := removePathEntry(updated, `c:\users\me\appdata\local\programs\morning\`)
	if !changed || removed != `C:\Windows` {
		t.Fatalf("removePathEntry = (%q, %v)", removed, changed)
	}

	portableDir := t.TempDir()
	portableExe := filepath.Join(portableDir, "morning_windows_amd64.exe")
	if err := os.WriteFile(portableExe, []byte("exe"), 0755); err != nil {
		t.Fatal(err)
	}
	if !shouldConsiderSettle(nil, portableExe, settleEnvState{}, true, nil) {
		t.Fatal("downloaded release name should trigger settle consideration")
	}
	if shouldConsiderSettle([]string{"version"}, portableExe, settleEnvState{}, true, nil) {
		t.Fatal("CLI args must skip settle")
	}
	if shouldConsiderSettle(nil, portableExe, settleEnvState{ci: "true"}, true, nil) {
		t.Fatal("CI must skip settle")
	}
	if shouldConsiderSettle(nil, portableExe, settleEnvState{noInstall: "1"}, true, nil) {
		t.Fatal("MORNING_NO_INSTALL=1 must skip settle")
	}
	if shouldConsiderSettle(nil, portableExe, settleEnvState{sshConnection: "1 2 3 4"}, true, nil) {
		t.Fatal("SSH_CONNECTION must skip settle")
	}
	if shouldConsiderSettle(nil, portableExe, settleEnvState{}, false, nil) {
		t.Fatal("non-interactive desktop must skip settle")
	}
	if err := os.WriteFile(filepath.Join(portableDir, portableMarkerFile), nil, 0644); err != nil {
		t.Fatal(err)
	}
	if !IsPortable(portableExe) || shouldConsiderSettle(nil, portableExe, settleEnvState{}, true, []string{portableDir}) {
		t.Fatal(".portable marker must skip settle")
	}

	if !isMorningBackupAside(".morning.exe.old-42") || !isMorningBackupAside(".MORNING.COM.OLD-7") {
		t.Fatal("morning backup aside patterns must match")
	}
	if isMorningBackupAside(".editor.exe.old-42") || isMorningBackupAside("morning.exe") {
		t.Fatal("foreign backup or non-backup file must not match morning backup aside pattern")
	}
	delCmd := buildSelfDeleteCmdLine([]string{`C:\Temp\a.exe`, `C:\Temp\b.com`}, `C:\Users\me\morning`)
	for _, want := range []string{
		`for /L %i in (1,1,20) do`,
		`ping -n 2 127.0.0.1 >nul`,
		`del /f /q "C:\Temp\a.exe" 2>nul`,
		`del /f /q "C:\Temp\b.com" 2>nul`,
		`rmdir "C:\Users\me\morning" 2>nul`,
		`if not exist "C:\Temp\a.exe" if not exist "C:\Temp\b.com" exit 0`,
	} {
		if !strings.Contains(delCmd, want) {
			t.Fatalf("self-delete cmd %q missing %q", delCmd, want)
		}
	}
}

func TestCurrentAndOlder(t *testing.T) {
	t.Parallel()
	for _, candidate := range []string{"v1.0.0", "v0.9.0"} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/latest" {
				t.Errorf("unexpected download %s", r.URL.Path)
			}
			fmt.Fprintf(w, `{"tag_name":%q}`, candidate)
		}))
		c := &Client{HTTP: server.Client(), URL: server.URL + "/latest", Version: "v1.0.0"}
		r, err := c.Check(t.Context())
		server.Close()
		if err != nil || r != nil {
			t.Fatalf("%s: %+v %v", candidate, r, err)
		}
	}
	for _, tc := range []struct {
		candidate, current string
		want               bool
	}{{"v1.10.0", "v1.9.0", true}, {"v2.0.0", "v1.99.0", true}, {"v1.0.0", "v1.0.0", false}, {"v1.0.0-rc.1", "v0.9.0", false}, {"v01.0.0", "v0.9.0", false}} {
		if Newer(tc.candidate, tc.current) != tc.want {
			t.Fatalf("newer %+v", tc)
		}
	}
	for _, tc := range []struct {
		candidate, installed string
		wantCmp              int
		wantOK               bool
	}{
		{"v0.1.3-win", "v0.1.2-win", 1, true},
		{"v0.1.2-win", "v0.1.3-win", -1, true},
		{"v0.1.3-win", "v0.1.3-win", 0, true},
		{"v0.1.3", "v0.1.3-win", 1, true},
		{"v0.1.3-rc.2", "v0.1.3-rc.1", 1, true},
		{"v0.1.3-rc.10", "v0.1.3-rc.2", 1, true},
		{"dev", "v0.1.3", 0, false},
	} {
		gotCmp, gotOK := compareSettleVersion(tc.candidate, tc.installed)
		if gotCmp != tc.wantCmp || gotOK != tc.wantOK {
			t.Fatalf("compareSettleVersion(%q, %q) = (%d, %v), want (%d, %v)", tc.candidate, tc.installed, gotCmp, gotOK, tc.wantCmp, tc.wantOK)
		}
	}
}

func TestVerifyMygoFile(t *testing.T) {
	t.Parallel()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	otherPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte("synthetic archive bytes")
	sum := sha256.Sum256(payload)
	file := MygoFile{
		App:     AppIdentifier,
		Kind:    "archive",
		Target:  "darwin-arm64",
		Version: "v1.2.3",
	}
	wantStatement := fmt.Sprintf("mygo-update-file-2\napp com.vibeidle.morning\nkind archive\ntarget darwin-arm64\nversion v1.2.3\nfrom \nsha256 %x\n", sum[:])
	if got := string(MygoStatement(file, payload)); got != wantStatement {
		t.Fatalf("statement = %q, want %q", got, wantStatement)
	}
	sig2 := SignMygoFile(key, file, payload)
	keyText := base64.StdEncoding.EncodeToString(pub)
	if err := VerifyMygoFile(keyText, file, payload, sig2); err != nil {
		t.Fatalf("VerifyMygoFile failed: %v", err)
	}
	if err := VerifyMygoFile(base64.StdEncoding.EncodeToString(otherPub), file, payload, sig2); err == nil {
		t.Fatal("accepted signature2 with wrong public key")
	}
	if err := VerifyMygoFile(keyText, file, []byte("tampered"), sig2); err == nil {
		t.Fatal("accepted signature2 with tampered payload")
	}
	for _, mutated := range []MygoFile{
		{App: "com.example.other", Kind: file.Kind, Target: file.Target, Version: file.Version},
		{App: file.App, Kind: "delta", Target: file.Target, Version: file.Version},
		{App: file.App, Kind: file.Kind, Target: "darwin-amd64", Version: file.Version},
		{App: file.App, Kind: file.Kind, Target: file.Target, Version: "v1.2.4"},
		{App: file.App, Kind: file.Kind, Target: file.Target, Version: file.Version, From: "v1.2.2"},
	} {
		if err := VerifyMygoFile(keyText, mutated, payload, sig2); err == nil {
			t.Fatalf("accepted signature2 for mutated file %+v", mutated)
		}
	}
}
