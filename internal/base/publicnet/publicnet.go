// Package publicnet provides an HTTP client that connects only to public addresses for downloading untrusted external URLs.
package publicnet

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/vibeidle/morning/pkg/errors"
)

// Client resolves and validates all addresses on each dial, pins the connection to a validated IP, and disables environment proxies.
// redirect decides whether to follow redirects; nil returns 3xx responses without following them.
func Client(timeout time.Duration, redirect func(*http.Request, []*http.Request) error) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, errors.ErrUnavailable
		}
		for _, ip := range ips {
			if !PublicAddress(ip) {
				return nil, errors.ErrPermissionDenied.New("Download requires a public network address.")
			}
		}
		dialer := net.Dialer{Timeout: 10 * time.Second}
		for _, ip := range ips {
			conn, e := dialer.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
			if e == nil {
				return conn, nil
			}
			err = e
		}
		return nil, err
	}
	if redirect == nil {
		redirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	return &http.Client{Transport: transport, Timeout: timeout, CheckRedirect: redirect}
}

// PublicAddress excludes private, loopback, link-local, documentation, translation, and reserved networks.
func PublicAddress(ip netip.Addr) bool {
	ip = ip.Unmap()
	if ip.Zone() != "" || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return false
	}
	if ip.Is6() && !netip.MustParsePrefix("2000::/3").Contains(ip) {
		return false
	}
	for _, prefix := range special {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

// ValidPublicHost checks that a hostname is not local or private at the syntax level, without resolving DNS.
// It excludes IP literals, localhost and its subdomains (case-insensitively and ignoring a trailing root dot),
// and single-label names that could resolve to private network aliases.
func ValidPublicHost(hostname string) bool {
	host := strings.ToLower(strings.TrimSuffix(hostname, "."))
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return false
	}
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return false
	}
	if !strings.ContainsRune(host, '.') {
		return false
	}
	return true
}

var special = func() []netip.Prefix {
	var result []netip.Prefix
	for _, cidr := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4", "2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20", "64:ff9b::/96"} {
		result = append(result, netip.MustParsePrefix(cidr))
	}
	return result
}()
