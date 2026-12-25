package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/update"
)

// TestReleaseSignatures runs serially because it sets MORNING_UPDATE_PRIVATE_KEY.
func TestReleaseSignatures(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("MORNING_UPDATE_PRIVATE_KEY", base64.StdEncoding.EncodeToString(key))
	dir := t.TempDir()
	for _, name := range []string{"morning_darwin_arm64.dmg", "morning_darwin_arm64.tar.gz", "morning_windows_amd64.exe", "install.ps1"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("synthetic "+name), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := run([]string{"sign", dir, "v1.2.3"}); err != nil {
		t.Fatal(err)
	}
	read := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	keyText := base64.StdEncoding.EncodeToString(pub)
	sums := read("SHA256SUMS")
	sig := read("SHA256SUMS.sig")
	if err := update.Verify(keyText, sums, string(sig)); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(sums), "# morning v1.2.3\n") || len(strings.Split(strings.TrimSpace(string(sums)), "\n")) != 6 {
		t.Fatalf("incomplete checksums: %s", sums)
	}
	if !strings.Contains(string(sums), "  morning_darwin_arm64.dmg\n") || !strings.Contains(string(sums), "  morning_darwin_arm64.tar.gz\n") || !strings.Contains(string(sums), "  morning_windows_amd64.exe\n") || !strings.Contains(string(sums), "  install.ps1\n") || !strings.Contains(string(sums), "  update-darwin-arm64.json\n") {
		t.Fatalf("missing expected checksum entries: %s", sums)
	}
	for _, forbidden := range []string{"morning_linux_", "morning_darwin_amd64", "update-darwin-amd64.json", "update-windows-amd64.json"} {
		if strings.Contains(string(sums), forbidden) {
			t.Fatalf("unexpected checksum entry %q: %s", forbidden, sums)
		}
	}
	var m struct {
		Version    string `json:"version"`
		URL        string `json:"url"`
		Size       int    `json:"size"`
		Signature  string `json:"signature"`
		Signature2 string `json:"signature2"`
	}
	if err := json.Unmarshal(read("update-darwin-arm64.json"), &m); err != nil {
		t.Fatal(err)
	}
	archive := read("morning_darwin_arm64.tar.gz")
	if m.Version != "v1.2.3" || m.URL != "https://github.com/vibeidle/morning/releases/download/v1.2.3/morning_darwin_arm64.tar.gz" || m.Size != len(archive) {
		t.Fatalf("manifest=%+v", m)
	}
	if err := update.Verify(keyText, archive, m.Signature); err != nil {
		t.Fatal(err)
	}
	if m.Signature2 == "" || m.Signature2 == m.Signature {
		t.Fatalf("missing or non-distinct signature2: %+v", m)
	}
	sum := sha256.Sum256(archive)
	canonical := fmt.Sprintf("mygo-update-file-2\napp com.vibeidle.morning\nkind archive\ntarget darwin-arm64\nversion v1.2.3\nfrom \nsha256 %x\n", sum[:])
	sig2Bytes, err := base64.StdEncoding.DecodeString(m.Signature2)
	if err != nil || !ed25519.Verify(pub, []byte(canonical), sig2Bytes) {
		t.Fatalf("signature2 failed canonical mygo-update-file-2 verification")
	}
	file := update.MygoFile{
		App:     update.AppIdentifier,
		Kind:    "archive",
		Target:  "darwin-arm64",
		Version: "v1.2.3",
	}
	if err := update.VerifyMygoFile(keyText, file, archive, m.Signature2); err != nil {
		t.Fatalf("VerifyMygoFile failed: %v", err)
	}
	wrongTarget := update.MygoFile{
		App:     update.AppIdentifier,
		Kind:    "archive",
		Target:  "darwin-amd64",
		Version: "v1.2.3",
	}
	if err := update.VerifyMygoFile(keyText, wrongTarget, archive, m.Signature2); err == nil {
		t.Fatalf("signature2 for arm64 unexpectedly verified for amd64")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 7 {
		t.Fatalf("unexpected release artifacts: %v", entries)
	}
	t.Setenv("MORNING_UPDATE_PRIVATE_KEY", "")
	if err := run([]string{"sign", dir, "v1.2.3"}); err == nil {
		t.Fatal("unsigned release accepted")
	}
}
