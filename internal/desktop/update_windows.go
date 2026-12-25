//go:build windows

package desktop

import (
	"net/http"

	"github.com/egoist/mygo/netproxy"
)

func desktopUpdateTransport() http.RoundTripper {
	return netproxy.Transport().Clone()
}
