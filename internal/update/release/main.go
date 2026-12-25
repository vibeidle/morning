// Package main signs or verifies locally built update assets; it never publishes them.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/vibeidle/morning/internal/update"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run(args []string) error {
	if len(args) == 2 && args[0] == "keygen" {
		pub, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(args[1], 0700); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(args[1], "update.key"), []byte(base64.StdEncoding.EncodeToString(key)), 0600); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(args[1], "update.pub"), []byte(base64.StdEncoding.EncodeToString(pub)), 0644)
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(os.Getenv("MORNING_UPDATE_PRIVATE_KEY")))
	if err != nil || len(key) != ed25519.PrivateKeySize {
		return fmt.Errorf("MORNING_UPDATE_PRIVATE_KEY must contain a base64 Ed25519 private key")
	}
	private := ed25519.PrivateKey(key)
	pub := base64.StdEncoding.EncodeToString(private.Public().(ed25519.PublicKey))
	if len(args) == 1 && args[0] == "public-key" {
		fmt.Println(pub)
		return nil
	}
	if len(args) != 3 || args[0] != "sign" {
		return fmt.Errorf("usage: release keygen DIRECTORY | public-key | sign DIRECTORY VERSION")
	}
	dir, version := args[1], args[2]
	if !update.Newer(version, "v0.0.0") && version != "v0.0.0" {
		return fmt.Errorf("invalid release version")
	}
	sign := func(b []byte) string {
		sum := sha256.Sum256(b)
		return base64.StdEncoding.EncodeToString(ed25519.Sign(private, sum[:]))
	}
	const darwinArch = "arm64"
	archiveName := "morning_darwin_" + darwinArch + ".tar.gz"
	payload, err := os.ReadFile(filepath.Join(dir, archiveName))
	if err != nil {
		return err
	}
	file := update.MygoFile{
		App:     update.AppIdentifier,
		Kind:    "archive",
		Target:  "darwin-" + darwinArch,
		Version: version,
	}
	sig2 := update.SignMygoFile(private, file, payload)
	if err := update.VerifyMygoFile(pub, file, payload, sig2); err != nil {
		return err
	}
	manifest := struct {
		Version    string `json:"version"`
		URL        string `json:"url"`
		Size       int    `json:"size"`
		Signature  string `json:"signature"`
		Signature2 string `json:"signature2"`
	}{
		Version:    version,
		URL:        "https://github.com/vibeidle/morning/releases/download/" + version + "/" + archiveName,
		Size:       len(payload),
		Signature:  sign(payload),
		Signature2: sig2,
	}
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "update-darwin-"+darwinArch+".json"), manifestBytes, 0644); err != nil {
		return err
	}
	names := []string{
		"morning_darwin_arm64.dmg",
		"morning_darwin_arm64.tar.gz",
		"morning_windows_amd64.exe",
		"install.ps1",
		"update-darwin-arm64.json",
	}
	var sums strings.Builder
	fmt.Fprintf(&sums, "# morning %s\n", version)
	for _, name := range names {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		fmt.Fprintf(&sums, "%s  %s\n", hex.EncodeToString(sum[:]), name)
	}
	b := []byte(sums.String())
	if err := update.Verify(pub, b, sign(b)); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS.sig"), []byte(sign(b)+"\n"), 0644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "SHA256SUMS"), b, 0644)
}
