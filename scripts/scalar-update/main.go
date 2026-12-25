// Package main implements scalar-update, validating and updating shared Scalar distribution assets without running npm install scripts.
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

const (
	registry         = "https://registry.npmjs.org/@scalar/api-reference"
	bundlePath       = "package/dist/browser/standalone.js"
	featuredPatch    = "morning-featured-clients-v1"
	upstreamFeatured = "[`shell/curl`,`ruby/native`,`node/undici`,`php/guzzle`,`python/python3`]"
	morningFeatured  = "[`shell/curl`,`go/native`,`node/undici`,`python/python3`]"
)

type metadata struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	License string `json:"license"`
	Dist    struct {
		Tarball   string `json:"tarball"`
		Integrity string `json:"integrity"`
	} `json:"dist"`
}

type distribution struct {
	Package            string `json:"package"`
	Version            string `json:"version"`
	Tarball            string `json:"tarball"`
	Integrity          string `json:"integrity"`
	BundlePath         string `json:"bundlePath"`
	BundleSHA256       string `json:"bundleSHA256"`
	SourceBundleSHA256 string `json:"sourceBundleSHA256"`
	Patch              string `json:"patch"`
	LicenseURL         string `json:"licenseURL"`
	LicenseSHA256      string `json:"licenseSHA256"`
}

func main() {
	version := "latest"
	if len(os.Args) > 2 || (len(os.Args) == 2 && os.Args[1] != "latest" && !stableVersion(os.Args[1])) {
		fmt.Fprintln(os.Stderr, "Usage: bash scripts/scalar-update.sh [latest|X.Y.Z]")
		os.Exit(2)
	}
	if len(os.Args) == 2 {
		version = os.Args[1]
	}
	if err := update(version, "internal/base/scalar"); err != nil {
		fmt.Fprintln(os.Stderr, "Scalar update failed:", err)
		os.Exit(1)
	}
	fmt.Println("Run: bash scripts/check.sh --static-only; run bash scripts/test.sh dev main for behavior tests, then verify /docs in a browser before committing.")
}

func stableVersion(version string) bool {
	return regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(version)
}

func fetch(url string) ([]byte, error) {
	client := &http.Client{Timeout: 60 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download %s: %s", url, resp.Status)
	}
	return io.ReadAll(resp.Body)
}

func update(version, dest string) error {
	data, err := fetch(registry + "/" + version)
	if err != nil {
		return err
	}
	var meta metadata
	if err := json.Unmarshal(data, &meta); err != nil {
		return err
	}
	if err := validateMetadata(meta, version); err != nil {
		return err
	}
	archive, err := fetch(meta.Dist.Tarball)
	if err != nil {
		return err
	}
	bundle, err := verifiedBundle(meta, archive)
	if err != nil {
		return err
	}
	sourceHash := fmt.Sprintf("%x", sha256.Sum256(bundle))
	bundle, err = patchFeaturedClients(bundle)
	if err != nil {
		return err
	}

	// The npm package omits the root LICENSE; pin the LICENSE file to a fixed commit in the official repository.
	data, err = fetch("https://api.github.com/repos/scalar/scalar/commits?path=LICENSE&per_page=1")
	if err != nil {
		return err
	}
	var commits []struct {
		SHA string `json:"sha"`
	}
	if err := json.Unmarshal(data, &commits); err != nil {
		return err
	}
	if len(commits) == 0 || !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(commits[0].SHA) {
		return fmt.Errorf("invalid Scalar license revision")
	}
	licenseURL := "https://raw.githubusercontent.com/scalar/scalar/" + commits[0].SHA + "/LICENSE"
	license, err := fetch(licenseURL)
	if err != nil {
		return err
	}
	if !bytes.Contains(license, []byte("MIT License")) || !bytes.Contains(license, []byte("Scalar")) {
		return fmt.Errorf("missing Scalar MIT license")
	}
	lock, err := json.Marshal(distribution{
		Package: meta.Name, Version: meta.Version, Tarball: meta.Dist.Tarball, Integrity: meta.Dist.Integrity,
		BundlePath: bundlePath, BundleSHA256: fmt.Sprintf("%x", sha256.Sum256(bundle)),
		SourceBundleSHA256: sourceHash, Patch: featuredPatch,
		LicenseURL: licenseURL, LicenseSHA256: fmt.Sprintf("%x", sha256.Sum256(license)),
	}, jsontext.WithIndent("  "))
	if err != nil {
		return err
	}

	// Write only after all downloads and checks succeed; staging in the same directory makes each file replacement atomic.
	temp := filepath.Join(dest, ".scalar-update-"+rand.Text())
	err = os.Mkdir(temp, 0o755)
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	files := []struct {
		name string
		data []byte
	}{
		{"scalar.js", bundle}, {"scalar.LICENSE", license}, {"distribution.json", append(lock, '\n')},
	}
	for _, file := range files {
		if err := os.WriteFile(filepath.Join(temp, file.name), file.data, 0o644); err != nil {
			return err
		}
	}
	for _, file := range files {
		if err := os.Rename(filepath.Join(temp, file.name), filepath.Join(dest, file.name)); err != nil {
			return err
		}
	}
	fmt.Printf("Scalar %s verified and pinned in %s/distribution.json\n", meta.Version, dest)
	return nil
}

// patchFeaturedClients replaces only the upstream featured list; ambiguous matches refuse the update and preserve the original distribution file.
func patchFeaturedClients(bundle []byte) ([]byte, error) {
	if bytes.Count(bundle, []byte(upstreamFeatured)) != 1 || bytes.Contains(bundle, []byte(morningFeatured)) {
		return nil, fmt.Errorf("scalar featured clients changed; review the patch before updating")
	}
	return bytes.Replace(bundle, []byte(upstreamFeatured), []byte(morningFeatured), 1), nil
}

func validateMetadata(meta metadata, requested string) error {
	if meta.Name != "@scalar/api-reference" || !stableVersion(meta.Version) {
		return fmt.Errorf("expected a stable @scalar/api-reference release")
	}
	if meta.License != "MIT" {
		return fmt.Errorf("scalar license changed; review the distribution before updating")
	}
	if requested != "latest" && meta.Version != requested {
		return fmt.Errorf("registry returned an unexpected version")
	}
	if meta.Dist.Tarball != registry+"/-/api-reference-"+meta.Version+".tgz" {
		return fmt.Errorf("registry returned an unexpected tarball URL")
	}
	return nil
}

func verifiedBundle(meta metadata, archive []byte) ([]byte, error) {
	sum := sha512.Sum512(archive)
	if meta.Dist.Integrity != "sha512-"+base64.StdEncoding.EncodeToString(sum[:]) {
		return nil, fmt.Errorf("npm tarball integrity mismatch")
	}
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	reader := tar.NewReader(gz)
	var bundle []byte
	for {
		header, err := reader.Next()
		if stderrors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if header.Name != bundlePath {
			continue
		}
		if bundle != nil || header.Typeflag != tar.TypeReg {
			return nil, fmt.Errorf("expected one regular standalone bundle in the package")
		}
		bundle, err = io.ReadAll(reader)
		if err != nil {
			return nil, err
		}
	}
	if len(bundle) == 0 {
		return nil, fmt.Errorf("missing standalone bundle")
	}
	return bundle, nil
}
