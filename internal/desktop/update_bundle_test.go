package desktop

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"

	"github.com/vibeidle/morning/internal/update"
)

func runIsolatedBundleDownloads(t *testing.T) {
	t.Helper()
	tmp := t.TempDir()
	pub, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(tmp, "update.key")
	if err := os.WriteFile(keyPath, []byte(base64.StdEncoding.EncodeToString(private)), 0600); err != nil {
		t.Fatal(err)
	}
	testBin := filepath.Join(tmp, "desktop.test")
	ldflags := fmt.Sprintf(
		"-X github.com/egoist/mygo.production=1 -X github.com/egoist/mygo.packageName=morning -X github.com/egoist/mygo.packageIdentifier=%s -X github.com/egoist/mygo.packageUpdateKey=%s -X github.com/egoist/mygo.packageUpdateFeed=https://example.invalid/update-darwin-%s.json",
		update.AppIdentifier,
		base64.StdEncoding.EncodeToString(pub),
		runtime.GOARCH,
	)
	build := exec.CommandContext(t.Context(), "go", "test", "-c", "-tags", "mygo_updates", "-ldflags", ldflags, "-o", testBin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("compile isolated bundle test binary: %v\n%s", err, out)
	}
	cmd := exec.CommandContext(t.Context(), testBin, "-test.run=^TestBundleDownloads$", "-test.v")
	cmd.Env = append(os.Environ(), "MORNING_TEST_UPDATE_KEY_FILE="+keyPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("isolated bundle drill failed: %v\n%s", err, out)
	}
	t.Log(string(out))
}

func generateReleaseManifest(t *testing.T, privateKeyText string, archive []byte, version string) []byte {
	t.Helper()
	releaseDir := t.TempDir()
	for _, name := range []string{
		"morning_darwin_arm64.dmg",
		"morning_darwin_arm64.tar.gz",
		"morning_windows_amd64.exe",
		"install.ps1",
	} {
		content := []byte("synthetic " + name)
		if name == "morning_darwin_arm64.tar.gz" {
			content = archive
		}
		if err := os.WriteFile(filepath.Join(releaseDir, name), content, 0755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.CommandContext(t.Context(), "go", "run", "../update/release", "sign", releaseDir, version)
	cmd.Env = append(os.Environ(), "MORNING_UPDATE_PRIVATE_KEY="+privateKeyText)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("release sign failed: %v\n%s", err, out)
	}
	manifest, err := os.ReadFile(filepath.Join(releaseDir, "update-darwin-arm64.json"))
	if err != nil {
		t.Fatal(err)
	}
	return manifest
}

// TestBundleDownloads is a specialized subprocess check: the test binary must be
// linked with mygo's production/feed/public-key flags and use a throwaway key file.
func TestBundleDownloads(t *testing.T) {
	if testing.Short() {
		t.Skip("specialized bundle subprocess test")
	}
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		t.Skip("requires Apple Silicon macOS app bundle")
	}
	keyFile := os.Getenv("MORNING_TEST_UPDATE_KEY_FILE")
	if keyFile == "" {
		runIsolatedBundleDownloads(t)
		return
	}
	raw, err := os.ReadFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	privateKeyText := strings.TrimSpace(string(raw))
	private, err := base64.StdEncoding.DecodeString(privateKeyText)
	if err != nil || len(private) != ed25519.PrivateKeySize {
		t.Fatal("invalid test key")
	}
	_, other, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	old, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte("synthetic bundle executable B\n")
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "morning.app/Contents/MacOS/morning", Mode: 0755, Size: int64(len(payload))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	wantEntries := []string{".morning.app.previous", "archive", "manifest", "morning.app"}
	fileMeta := update.MygoFile{
		App:     update.AppIdentifier,
		Kind:    "archive",
		Target:  "darwin-" + runtime.GOARCH,
		Version: "v2.0.0",
	}
	cases := []struct {
		name string
		want string
	}{
		{name: "valid"},
		{name: "release tool manifest"},
		{name: "missing signature2", want: "has no signature2"},
		{name: "wrong key", want: "not signed"},
		{name: "tampered archive", want: "not signed"},
		{name: "truncated archive", want: "downloaded"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			bundle := filepath.Join(dir, "morning.app")
			exe := filepath.Join(bundle, "Contents", "MacOS", "morning")
			if err := os.MkdirAll(filepath.Dir(exe), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(exe, old, 0755); err != nil {
				t.Fatal(err)
			}
			data := bytes.Clone(archive.Bytes())
			signer := ed25519.PrivateKey(private)
			if tc.name == "wrong key" {
				signer = other
			}
			var manifestBytes []byte
			if tc.name == "release tool manifest" {
				manifestBytes = generateReleaseManifest(t, privateKeyText, data, "v2.0.0")
			} else {
				sum := sha256.Sum256(data)
				manifest := map[string]any{
					"version":   "v2.0.0",
					"url":       "archive",
					"size":      len(data),
					"signature": base64.StdEncoding.EncodeToString(ed25519.Sign(signer, sum[:])),
				}
				if tc.name != "missing signature2" {
					manifest["signature2"] = update.SignMygoFile(signer, fileMeta, data)
				}
				manifestBytes, err = json.Marshal(manifest)
				if err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "tampered archive" {
				data[len(data)-1] ^= 1
			}
			if tc.name == "truncated archive" {
				data = data[:len(data)/2]
			}
			for name, b := range map[string][]byte{"manifest": manifestBytes, "archive": data} {
				if err := os.WriteFile(filepath.Join(dir, name), b, 0600); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestBundleHelper$", "-test.v")
			cmd.Env = append(os.Environ(), "MORNING_TEST_BUNDLE_SOURCE="+dir, "MORNING_HOME="+filepath.Join(dir, "home"), "GORACE=atexit_sleep_ms=0")
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("helper failed: %v %s", err, out)
			}
			if tc.want != "" {
				if !strings.Contains(string(out), tc.want) {
					t.Fatalf("missing failure %s: %s", tc.want, out)
				}
				b, err := os.ReadFile(exe)
				if err != nil || !bytes.Equal(b, old) {
					t.Fatal("refused update changed installed executable")
				}
				if _, err := os.Stat(filepath.Join(dir, ".morning.app.previous")); !os.IsNotExist(err) {
					t.Fatalf("refused update created rollback backup: %v", err)
				}
			} else {
				if !strings.Contains(string(out), "update staged") {
					t.Fatalf("not staged: %s", out)
				}
				deadline := time.Now().Add(3 * time.Second)
				for {
					b, readErr := os.ReadFile(exe)
					entries, listErr := os.ReadDir(dir)
					names := make([]string, 0, len(entries))
					for _, entry := range entries {
						names = append(names, entry.Name())
					}
					if readErr == nil && bytes.Equal(b, payload) && listErr == nil && slices.Equal(names, wantEntries) {
						break
					}
					if time.Now().After(deadline) {
						t.Fatalf("bundle replacement or cleanup did not finish: %v names=%v want=%v", readErr, names, wantEntries)
					}
					time.Sleep(5 * time.Millisecond)
				}
				prevDir := filepath.Join(dir, ".morning.app.previous")
				prevExe, err := os.ReadFile(filepath.Join(prevDir, "morning.app", "Contents", "MacOS", "morning"))
				if err != nil || !bytes.Equal(prevExe, old) {
					t.Fatalf("rollback backup executable mismatch: err=%v len=%d want=%d", err, len(prevExe), len(old))
				}
				prevMark, err := os.ReadFile(filepath.Join(prevDir, "update"))
				if err != nil || strings.TrimSpace(string(prevMark)) != "v2.0.0" {
					t.Fatalf("rollback backup mark = %q err=%v, want v2.0.0", string(prevMark), err)
				}
			}
			matches, err := filepath.Glob(filepath.Join(dir, "*.app"))
			if err != nil || len(matches) != 1 {
				t.Fatalf("extra bundles: %v %v", matches, err)
			}
		})
	}
}

type bundleSource string

func (s bundleSource) Manifest(_ context.Context, _ bool) (io.ReadCloser, error) {
	return os.Open(filepath.Join(string(s), "manifest"))
}
func (s bundleSource) Open(_ context.Context, name string) (io.ReadCloser, error) {
	releaseURL := "https://github.com/vibeidle/morning/releases/download/v2.0.0/morning_darwin_" + runtime.GOARCH + ".tar.gz"
	if name != "archive" && name != releaseURL {
		return nil, fmt.Errorf("unexpected asset: %s", name)
	}
	return os.Open(filepath.Join(string(s), "archive"))
}

func TestBundleHelper(t *testing.T) {
	dir := os.Getenv("MORNING_TEST_BUNDLE_SOURCE")
	if dir == "" {
		return
	}
	home := os.Getenv("MORNING_HOME")
	if !strings.HasPrefix(home, dir+string(os.PathSeparator)) {
		t.Fatal("unsafe home")
	}
	mygo.App.SetVersion("v1.0.0")
	mygo.Updater.SetSource(bundleSource(dir))
	up, err := mygo.Updater.Check(t.Context())
	if err != nil {
		fmt.Println(err)
		return
	}
	if up == nil {
		t.Fatal("check: no update found")
	}
	if up.Version != "v2.0.0" {
		t.Fatal("wrong version")
	}
	if err := up.Install(t.Context(), nil); err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("update staged")
}
