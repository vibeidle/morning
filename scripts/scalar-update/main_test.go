package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha512"
	"encoding/base64"
	"strings"
	"testing"
)

func TestVerifiedBundle(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		kind    byte
		copies  int
		corrupt bool
		want    string
	}{
		{"valid", tar.TypeReg, 1, false, ""},
		{"corrupt", tar.TypeReg, 1, true, "integrity"},
		{"symlink", tar.TypeSymlink, 1, false, "regular"},
		{"duplicate", tar.TypeReg, 2, false, "regular"},
		{"missing", tar.TypeReg, 0, false, "missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var data bytes.Buffer
			gz := gzip.NewWriter(&data)
			archive := tar.NewWriter(gz)
			for range tc.copies {
				header := &tar.Header{Name: bundlePath, Typeflag: tc.kind, Mode: 0o644}
				if tc.kind == tar.TypeReg {
					header.Size = 4
				} else {
					header.Linkname = "/outside"
				}
				if err := archive.WriteHeader(header); err != nil {
					t.Fatal(err)
				}
				if header.Size > 0 {
					if _, err := archive.Write([]byte("test")); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := archive.Close(); err != nil {
				t.Fatal(err)
			}
			if err := gz.Close(); err != nil {
				t.Fatal(err)
			}
			meta := metadata{}
			sum := sha512.Sum512(data.Bytes())
			meta.Dist.Integrity = "sha512-" + base64.StdEncoding.EncodeToString(sum[:])
			if tc.corrupt {
				data.WriteString("corrupt")
			}
			bundle, err := verifiedBundle(meta, data.Bytes())
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("error=%v, want %s", err, tc.want)
				}
			} else if err != nil || string(bundle) != "test" {
				t.Fatalf("bundle=%q error=%v", bundle, err)
			}
		})
	}
}

func TestFeaturedClientsPatch(t *testing.T) {
	t.Parallel()
	source := []byte("before; clients=[`shell/curl`,`ruby/native`,`node/undici`,`php/guzzle`,`python/python3`]; after")
	patched, err := patchFeaturedClients(source)
	if err != nil || string(patched) != "before; clients=[`shell/curl`,`go/native`,`node/undici`,`python/python3`]; after" {
		t.Fatalf("patch=%s error=%v", patched, err)
	}
	for _, invalid := range [][]byte{[]byte("changed upstream"), bytes.Repeat(source, 2), patched} {
		if _, err := patchFeaturedClients(invalid); err == nil {
			t.Fatal("ambiguous or changed bundle accepted")
		}
	}
}

func TestMetadataPolicy(t *testing.T) {
	t.Parallel()
	valid := metadata{Name: "@scalar/api-reference", Version: "1.2.3", License: "MIT"}
	valid.Dist.Tarball = registry + "/-/api-reference-1.2.3.tgz"
	for _, requested := range []string{"latest", "1.2.3"} {
		if err := validateMetadata(valid, requested); err != nil {
			t.Fatal(err)
		}
	}
	for _, field := range []string{"name", "version", "license", "tarball", "requested"} {
		t.Run(field, func(t *testing.T) {
			meta, requested := valid, "latest"
			switch field {
			case "name":
				meta.Name = "another-package"
			case "version":
				meta.Version = "1.2.3-rc1"
			case "license":
				meta.License = "proprietary"
			case "tarball":
				meta.Dist.Tarball = "https://example.com/package.tgz"
			case "requested":
				requested = "1.2.2"
			}
			if err := validateMetadata(meta, requested); err == nil {
				t.Fatal("unexpected distribution accepted")
			}
		})
	}
}
