package publicnet

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"github.com/vibeidle/morning/pkg/errors"
)

func TestPublicAddress(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"0.1.2.3", "127.0.0.1", "::1", "::ffff:127.0.0.1", "10.0.0.1", "172.16.0.1", "192.168.1.1", "169.254.169.254", "100.64.0.1", "192.0.2.1", "198.18.0.1", "240.0.0.1", "2001:db8::1", "64:ff9b::7f00:1", "2002::1", "fc00::1", "fe80::1", "fe80::1%eth0", "2606:4700:4700::1111%eth0", "ff02::1"} {
		if PublicAddress(netip.MustParseAddr(raw)) {
			t.Errorf("accepted %s", raw)
		}
	}
	for _, raw := range []string{"8.8.8.8", "2606:4700:4700::1111"} {
		if !PublicAddress(netip.MustParseAddr(raw)) {
			t.Errorf("rejected %s", raw)
		}
	}
}

// TestClientRejectsLoopback cancels the public-address control before dialing so it never needs a live public network.
func TestClientRejectsLoopback(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("loopback reached") }))
	defer server.Close()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	client := Client(time.Second, nil)
	defer client.CloseIdleConnections()
	if _, err := client.Do(req); !errors.Is(err, errors.ErrPermissionDenied) {
		t.Fatalf("loopback: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	conn, err := client.Transport.(*http.Transport).DialContext(ctx, "tcp", "8.8.8.8:443")
	if conn != nil {
		conn.Close()
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("public address did not reach dial: %v", err)
	}
}

func TestValidPublicHost(t *testing.T) {
	t.Parallel()
	tests := map[string]bool{
		"s3.example.com":         true,
		"S3.EXAMPLE.COM":         true,
		"s3.example.com.":        true,
		"cdn.cloudflare.com":     true,
		"storage.googleapis.com": true,
		"example.co.uk":          true,
		"localhost":              false,
		"LOCALHOST":              false,
		"LocalHost":              false,
		"localhost.":             false,
		"LOCALHOST.":             false,
		"app.localhost":          false,
		"APP.LOCALHOST":          false,
		"sub.LocalHost.":         false,
		"sub.localhost":          false,
		"anything.localhost":     false,
		"intranet":               false,
		"intranet.":              false,
		"server":                 false,
		"prod":                   false,
		"127.0.0.1":              false,
		"127.0.0.1.":             false,
		"10.0.0.1":               false,
		"192.168.1.1":            false,
		"172.16.0.1":             false,
		"[::1]":                  false,
		"::1":                    false,
		"[::ffff:127.0.0.1]":     false,
		"::ffff:127.0.0.1":       false,
		"[::ffff:8.8.8.8]":       false,
		"[fc00::1]":              false,
		"[fe80::1]":              false,
		"100.64.0.1":             false,
		"169.254.1.1":            false,
		"192.0.2.1":              false,
		"198.18.0.1":             false,
		"8.8.8.8":                false,
		"[2606:4700:4700::1111]": false,
		"":                       false,
		".":                      false,
	}
	for hostname, want := range tests {
		if got := ValidPublicHost(hostname); got != want {
			t.Errorf("ValidPublicHost(%q) = %v, want %v", hostname, got, want)
		}
	}
}
