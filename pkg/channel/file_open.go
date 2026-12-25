package channel

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/url"
	"strings"

	channelhttp "github.com/vibeidle/morning/pkg/channel/http"
	"github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
)

type identityKey struct{}

// ChannelID returns the registered identity bound to this reverse request; empty for independent local calls.
func ChannelID(ctx context.Context) string { v, _ := ctx.Value(identityKey{}).(string); return v }

// WithChannelID binds a trusted registered identity for adapter and independent handler tests.
func WithChannelID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, identityKey{}, id)
}

// ErrFileNotFound signals that OpenFile's local callback has no local copy of the file.
// Any callback error matching errors.Is(err, errors.ErrNotFound), including this value, is treated as a miss.
var ErrFileNotFound = errors.ErrNotFound.New("File is not stored locally.")

// LocalFile reads a locally stored file by fileID and descriptive suffix (`<fileID>[.ext][/name][?query]`),
// returning its complete content and MIME type, or ErrFileNotFound if not stored.
type LocalFile func(ctx context.Context, path string) (io.ReadCloser, string, error)

// OpenFile reads the complete content of a media reference; the caller closes the returned stream.
// Supply a deadline on ctx to bound the download, including the trusted first hop to morning.
//
//   - Every media://<fileID> reference calls local first; a miss resolves through morning.
//   - Other cases obtain the current URL through MorningURL's public POST /files (ordinary HTTP, outside the tunnel).
//     Addresses starting with / are resolved against MorningURL before download; 302 redirects follow only absolute HTTPS URLs, at most 5 times,
//     connecting only to public addresses without carrying credentials.
//   - http(s) URLs are also validated through POST /files before download.
//
// Resolution failures map as follows: not_found to errors.ErrNotFound, pending to errors.ErrNotFound,
// offline to errors.ErrUnavailable, invalid to errors.ErrInvalidArgument.
func (r *Service) OpenFile(ctx context.Context, raw string, local LocalFile) (io.ReadCloser, string, error) {
	if strings.HasPrefix(raw, "media://") {
		ref, err := mediaref.Parse(raw)
		if err != nil {
			return nil, "", errors.ErrInvalidArgument
		}
		if local != nil {
			body, mime, err := local(ctx, ref.FilePath())
			if err == nil || !errors.Is(err, errors.ErrNotFound) {
				return body, mime, err
			}
		}

	}
	target, err := r.resolveFile(ctx, raw)
	if err != nil {
		return nil, "", err
	}
	return r.download(ctx, target, r.trustedTarget(raw, target))
}

// trustedTarget reports whether the first hop may use a client without network location restrictions: only morning's own address is trusted.
// morning Resolve may resolve media://<fileID> to a user-provided source URL, which cannot be trusted.
func (r *Service) trustedTarget(raw, target string) bool {
	return strings.HasPrefix(target, r.origin+"/")
}

// resolveFile resolves one reference through morning's public POST /files and returns an absolute URL ready to request.
func (r *Service) resolveFile(ctx context.Context, raw string) (string, error) {
	body, err := json.Marshal(model.FileResolveRequest{Refs: []string{raw}})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.origin+"/files", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.http.Do(req)
	if err != nil {
		return "", err
	}
	var result model.FileResolveResponse
	if err := channelhttp.DecodeResponse(resp, &result); err != nil {
		return "", err
	}
	if len(result.Items) != 1 || result.Items[0].Ref != raw {
		return "", errors.ErrUpstream.New("morning returned mismatched file results.")
	}
	item := result.Items[0]
	switch item.Error {
	case "":
	case model.FileErrorNotFound:
		return "", errors.ErrNotFound.New("File not found.")
	case model.FileErrorPending:
		return "", errors.ErrNotFound.New("File not found.")
	case model.FileErrorOffline:
		return "", errors.ErrUnavailable.New("File provider is offline.")
	case model.FileErrorInvalid:
		return "", errors.ErrInvalidArgument.New("Invalid media reference.")
	default:
		return "", errors.ErrUpstream.New("Unknown file resolution error.")
	}
	return r.morningTarget(item.URL)
}

// morningTarget resolves relative addresses starting with / against MorningURL; absolute URLs must be http(s) without credentials.
func (r *Service) morningTarget(raw string) (string, error) {
	invalid := errors.ErrUpstream.New("Invalid file URL.")
	if strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "//") {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "" || u.Host != "" || u.Fragment != "" {
			return "", invalid
		}
		return r.origin + raw, nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return "", invalid
	}
	return raw, nil
}

// download reads URL content; trusted first hops have no network location restriction, while other hops and subsequent 302 redirects use a public-network-only client.
func (r *Service) download(ctx context.Context, target string, trusted bool) (io.ReadCloser, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, "", errors.ErrUpstream
	}
	client := redirectedFileClient()
	if trusted {
		client = &http.Client{
			Transport:     r.http.Transport,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	response, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		return nil, "", errors.ErrUpstream.Wrap(err, "File download failed.")
	}
	for redirects := 0; response.StatusCode == http.StatusFound; redirects++ {
		next, e := response.Location()
		response.Body.Close()
		client.CloseIdleConnections()
		if e != nil || redirects >= 5 || next.Scheme != "https" || next.Hostname() == "" || next.User != nil || next.Fragment != "" {
			return nil, "", errors.ErrUpstream.New("Invalid file redirect.")
		}
		req, e = http.NewRequestWithContext(ctx, http.MethodGet, next.String(), nil)
		if e != nil {
			return nil, "", errors.ErrUpstream
		}
		client = redirectedFileClient()
		response, e = client.Do(req)
		if e != nil {
			client.CloseIdleConnections()
			if ctx.Err() != nil {
				return nil, "", ctx.Err()
			}
			return nil, "", errors.ErrUpstream.New("File download failed.")
		}
	}
	if response.StatusCode != http.StatusOK {
		response.Body.Close()
		client.CloseIdleConnections()
		return nil, "", &channelhttp.StatusError{Status: response.StatusCode}
	}
	return &fileBody{ReadCloser: response.Body, client: client}, response.Header.Get("Content-Type"), nil
}

type fileBody struct {
	io.ReadCloser
	client *http.Client
}

func (b *fileBody) Close() error {
	err := b.ReadCloser.Close()
	b.client.CloseIdleConnections()
	return err
}
