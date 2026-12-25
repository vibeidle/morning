package file

import (
	"net/http"
	"net/url"

	"github.com/vibeidle/morning/internal/base/publicnet"
	"github.com/vibeidle/morning/pkg/errors"
)

// validateDownloadURL allows only HTTP(S) URLs without embedded credentials; network destinations are checked when dialing.
func validateDownloadURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return errors.ErrInvalidArgument.New("Expected an HTTP or HTTPS URL without credentials.")
	}
	return nil
}

// safeDownloadClient connects only to public addresses, including redirects.
func safeDownloadClient() *http.Client {
	return publicnet.Client(downloadTimeout, func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.ErrInvalidArgument.New("Too many redirects.")
		}
		return validateDownloadURL(req.URL.String())
	})
}
