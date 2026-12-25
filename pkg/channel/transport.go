package channel

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/vibeidle/morning/pkg/errors"
)

func morningTransport(raw string) (string, *http.Transport, error) {
	transport := &http.Transport{Proxy: http.ProxyFromEnvironment, TLSHandshakeTimeout: 10 * time.Second, MaxResponseHeaderBytes: 64 << 10, ResponseHeaderTimeout: 20 * time.Second, IdleConnTimeout: 30 * time.Second}
	if path, socket := strings.CutPrefix(raw, "unix://"); socket {
		if !filepath.IsAbs(path) || path == "/" || strings.ContainsAny(path, "?#\x00\r\n") {
			return "", nil, errors.ErrInvalidArgument.New("MorningURL requires an absolute socket path after unix://.")
		}
		transport.Proxy = nil
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", filepath.FromSlash(path))
		}
		return "http://morning.internal", transport, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#") {
		return "", nil, errors.ErrInvalidArgument.New("MorningURL must be an HTTP(S) origin or unix:// absolute socket path.")
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || (u.Path != "" && u.Path != "/") {
		return "", nil, errors.ErrInvalidArgument.New("MorningURL must be an HTTP(S) origin or unix:// absolute socket path.")
	}
	return strings.TrimRight(raw, "/"), transport, nil
}
