package channelclient

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/vibeidle/morning/internal/base/publicnet"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
)

// FileResolveResp returns each reference's result in request order.
type FileResolveResp struct {
	// Items corresponds one-to-one with the request Refs.
	Items []FileResolveItem `json:"items"`
}

// FileResolveItem is the URL or error for one reference; empty URL means morning proxies the read.
type FileResolveItem struct {
	// Ref echoes the request reference unchanged.
	Ref string `json:"ref"`
	// URL is an absolute HTTPS direct download URL; empty means no direct URL.
	URL string `json:"url,omitempty"`
	// ExpiresAt is the URL expiry time in RFC 3339; permanent URLs omit it.
	ExpiresAt string `json:"expiresAt,omitempty"`
	// Error is not_found, pending, offline, or invalid.
	Error string `json:"error,omitempty"`
	// Probed is set only by a linked morning instance whose positive answer came from a HEAD probe of a Channel without
	// file.resolve; the receiver locates the file with it and never records ownership. A Channel setting it only weakens its answer.
	Probed bool `json:"probed,omitempty"`
}

// fileHeaders lists conditional and range request headers forwarded to the Channel; credentials and Cookies are not forwarded.
var fileHeaders = []string{"Range", "If-Range", "If-None-Match", "If-Modified-Since"}

// GetFile reads the Channel's /files/<fileID>[description]?<query> with GET or HEAD, preserving the description suffix and query.
// It returns 2xx, 304, 416, and 302 with validated Location unchanged; the caller closes Body. Other statuses become application errors.
// A redirect must be absolute HTTPS without credentials or a fragment. The caller checks the network destination before following it.
// GetFile neither follows redirects nor retries.
func (c *Client) GetFile(ctx context.Context, method string, ref mediaref.Reference, header http.Header) (*http.Response, error) {
	if c.rpc != nil {
		return c.rpc.GetFile(ctx, method, ref, header)
	}
	if method != http.MethodGet && method != http.MethodHead || ref.FileID == "" {
		return nil, errors.ErrInvalidArgument
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://channel.internal/files/"+ref.FilePath(), nil)
	if err != nil {
		return nil, errors.ErrInvalidArgument
	}
	for _, name := range fileHeaders {
		if v := header.Values(name); len(v) > 0 {
			req.Header[name] = v
		}
	}
	resp, err := publicnet.DoWithIdleTimeout(c.http, req, 60*time.Second)
	if err != nil {
		return nil, transportError(err, true)
	}
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300, resp.StatusCode == http.StatusNotModified, resp.StatusCode == http.StatusRequestedRangeNotSatisfiable:
		return resp, nil
	case resp.StatusCode == http.StatusFound:
		if _, ok := parseRedirectURL(resp.Header.Get("Location")); !ok {
			resp.Body.Close()
			return nil, errors.ErrUpstream.New("Invalid file redirect.")
		}
		return resp, nil
	default:
		resp.Body.Close()
		return nil, remoteError(resp.StatusCode, nil)
	}
}

// parseRedirectURL checks the shared wire syntax rules for Channel file redirects:
// absolute HTTPS URL with a host and without user information, fragments, or opaque paths.
func parseRedirectURL(raw string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return nil, false
	}
	return u, true
}

// ValidRedirect accepts only absolute HTTPS public object storage URLs without user information or fragments.
// It rejects localhost, *.localhost, single-label hostnames, and private IPs to prevent SSRF.
func ValidRedirect(raw string) bool {
	u, ok := parseRedirectURL(raw)
	return ok && publicnet.ValidPublicHost(u.Hostname())
}

// ResolveFiles resolves this Channel's references in a batch through file.resolve; the result length must match the request.
func (c *Client) ResolveFiles(ctx context.Context, refs []string) ([]FileResolveItem, error) {
	if len(refs) == 0 || len(refs) > 100 {
		return nil, errors.ErrInvalidArgument
	}
	result, err := c.standard[FileResolveResp](ctx, ToolFileResolve, FileResolveReq{Refs: refs})
	if err != nil {
		return nil, err
	}
	if len(result.Items) != len(refs) {
		return nil, errors.ErrUpstream.New("Channel returned mismatched file results.")
	}
	for i, item := range result.Items {
		if item.Ref != refs[i] {
			return nil, errors.ErrUpstream.New("Channel returned mismatched file results.")
		}
	}
	return result.Items, nil
}
