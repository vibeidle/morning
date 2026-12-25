package channelclient

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
)

func TestGetFile(t *testing.T) {
	t.Parallel()
	const fid = "file_0000000000e008000000000000"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("credential forwarded")
		}
		switch r.URL.Query().Get("case") {
		case "redirect":
			w.Header().Set("Location", "https://bucket.example.com/"+fid+"?sig=1")
			w.Header().Set("Cache-Control", "private, no-store")
			w.WriteHeader(http.StatusFound)
		case "bad-redirect":
			w.Header().Set("Location", "http://127.0.0.1/x")
			w.WriteHeader(http.StatusFound)
		case "missing":
			w.WriteHeader(http.StatusNotFound)
		case "range":
			if r.Header.Get("Range") != "bytes=0-1" || r.Header.Get("If-Range") != `"v1"` {
				t.Error("conditional headers lost", r.Header)
			}
			w.Header().Set("Content-Range", "bytes 0-1/4")
			w.WriteHeader(http.StatusPartialContent)
			io.WriteString(w, "da")
		default:
			if r.URL.EscapedPath() != "/files/"+fid+"/%E5%9B%BE.jpg" || r.URL.RawQuery != "x=1&x=2" {
				t.Errorf("description lost: %s?%s", r.URL.EscapedPath(), r.URL.RawQuery)
			}
			io.WriteString(w, "data")
		}
	}))
	defer server.Close()
	client := New(rewriteTransport{server.URL}, time.Second)
	ref := func(raw string) mediaref.Reference {
		r, err := mediaref.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	header := http.Header{"Authorization": {"Bearer secret"}, "Cookie": {"a=b"}}
	resp, err := client.GetFile(t.Context(), http.MethodGet, ref("media://"+fid+"/%E5%9B%BE.jpg?x=1&x=2"), header)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "data" {
		t.Fatal(resp.StatusCode, string(body))
	}
	header.Set("Range", "bytes=0-1")
	header.Set("If-Range", `"v1"`)
	if resp, err = client.GetFile(t.Context(), http.MethodGet, ref("media://"+fid+".jpg?case=range"), header); err != nil || resp.StatusCode != 206 {
		t.Fatal(resp, err)
	}
	resp.Body.Close()
	if resp, err = client.GetFile(t.Context(), http.MethodHead, ref("media://"+fid+"?case=redirect"), nil); err != nil || resp.StatusCode != 302 || resp.Header.Get("Cache-Control") != "private, no-store" {
		t.Fatal(resp, err)
	}
	resp.Body.Close()
	if _, err = client.GetFile(t.Context(), http.MethodGet, ref("media://"+fid+"?case=bad-redirect"), nil); !errors.Is(err, errors.ErrUpstream) {
		t.Fatal("unsafe redirect accepted", err)
	}
	if _, err = client.GetFile(t.Context(), http.MethodGet, ref("media://"+fid+"?case=missing"), nil); !errors.Is(err, errors.ErrNotFound) {
		t.Fatal(err)
	}
	if _, err = client.GetFile(t.Context(), http.MethodPost, ref("media://"+fid), nil); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatal(err)
	}
}

func TestValidRedirect(t *testing.T) {
	t.Parallel()
	tests := map[string]bool{
		"https://s3.example.com/a?sig=1":      true,
		"https://cdn.example.com/file.jpg":    true,
		"https://storage.googleapis.com/file": true,
		"http://s3.example.com/a":             false,
		"ftp://s3.example.com/a":              false,
		"https://user@s3.example.com/a":       false,
		"https://user:pass@s3.example.com":    false,
		"https://s3.example.com/a#x":          false,
		"/relative":                           false,
		"":                                    false,
		"https://localhost/file":              false,
		"https://sub.localhost/file":          false,
		"https://app.localhost:8080/x":        false,
		"https://127.0.0.1/file":              false,
		"https://10.0.0.1/file":               false,
		"https://192.168.1.1/file":            false,
		"https://172.16.0.1/file":             false,
		"https://[::1]/file":                  false,
		"https://[fc00::1]/file":              false,
		"https://[fe80::1]/file":              false,
		"https://100.64.0.1/file":             false,
		"https://169.254.1.1/file":            false,
		"https://intranet/file":               false,
		"https://server/file":                 false,
	}
	for raw, want := range tests {
		if got := ValidRedirect(raw); got != want {
			t.Errorf("ValidRedirect(%q) = %v, want %v", raw, got, want)
		}
	}
}
