package qiniu

import (
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/qiniu/go-sdk/v7/client"

	"github.com/vibeidle/morning/internal/base/conf"
)

type responseTransport func(*http.Request) (*http.Response, error)

func (f responseTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestDeleteMissingObjectIsIdempotent exercises the SDK's actual error decoding.
// It runs serially because it replaces client.DefaultClient.
func TestDeleteMissingObjectIsIdempotent(t *testing.T) {
	previous := client.DefaultClient
	t.Cleanup(func() { client.DefaultClient = previous })
	s, err := New("test", conf.QiniuConfig{AccessKey: "test-key", SecretKey: "test-secret", BucketName: "test-bucket", Domain: "https://example.invalid"})
	if err != nil {
		t.Fatal(err)
	}
	for _, code := range []int{200, 612, 401} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			client.DefaultClient = client.Client{Client: &http.Client{Transport: responseTransport(func(r *http.Request) (*http.Response, error) {
				if !strings.HasPrefix(r.URL.Path, "/delete/") {
					t.Fatalf("unexpected SDK request: %s", r.URL.Path)
				}
				return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {"application/json"}, "X-Reqid": {"test-request"}}, Body: io.NopCloser(strings.NewReader(`{"error":"object missing or denied"}`)), Request: r}, nil
			})}}
			err := s.Delete(t.Context(), "missing-file")
			if (err != nil) != (code == 401) {
				t.Fatalf("Delete: err=%v", err)
			}
		})
	}
}
