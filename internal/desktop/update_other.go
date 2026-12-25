//go:build !windows

package desktop

import "net/http"

func desktopUpdateTransport() http.RoundTripper {
	return http.DefaultTransport
}
