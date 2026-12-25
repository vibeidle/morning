// Package agentmedia converts stable media references to model input at the model boundary, reusing the file service's Resolve method.
package agentmedia

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/publicnet"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// Files owns reference resolution and verified full-content reads.
type Files interface {
	Resolve(context.Context, []string) ([]model.FileAddress, error)
	Open(context.Context, string, base.ChannelID) (*http.Response, error)
}

// Service only resolves media; it neither calls models nor downloads saved files again.
type Service struct {
	files Files
	// origin is the explicitly configured public morning URL (MORNING_PUBLIC_URL); empty means providers cannot reach this instance.
	// A loopback URL derived from the listen address is not used.
	origin string
}

// New injects the file domain and explicitly configured public URL.
func New(files Files, origin string) *Service {
	return &Service{files: files, origin: strings.TrimRight(origin, "/")}
}

// Prepare converts media for the provider protocol, recording references and the actual transport used.
func (s *Service) Prepare(ctx context.Context, r llm.Request) (llm.Request, llm.Request, error) {
	return llm.PrepareMedia(ctx, r, s.resolve)
}

// unreadNotes supplies a one-line model input note for each resolution failure without failing the whole turn.
var unreadNotes = map[string]string{
	model.FileErrorNotFound: "[Attachment unread: the file cannot currently be located; it may not be registered yet or may have been deleted.]",
	model.FileErrorPending:  "[Attachment unread: the file upload has not finished.]",
	model.FileErrorOffline:  "[Attachment unread: the source is offline and temporarily unavailable.]",
}

// resolve converts a stable reference to content the model can consume.
//
// Prefer URLs because they produce much smaller requests than base64. Pass publicly reachable URLs from Resolve (signed URLs, public domains,
// /files paths with a configured public URL, or source http(s) URLs) directly to the provider; otherwise read and inline the content so the model can still read the attachment.
// Without MORNING_PUBLIC_URL, instance-hosted files stay relative paths and are always inlined.
func (s *Service) resolve(ctx context.Context, ref llm.MediaRef) (llm.MediaData, error) {
	addresses, err := s.files.Resolve(ctx, []string{ref.Media.URL})
	if err != nil {
		return llm.MediaData{}, err
	}
	if len(addresses) != 1 {
		return llm.MediaData{}, errors.ErrInternal.New("File resolution returned mismatched results.")
	}
	address := addresses[0]
	if address.Error != "" {
		if note, ok := unreadNotes[address.Error]; ok {
			return llm.MediaData{}, &llm.MediaUnread{Note: note}
		}
		return llm.MediaData{}, errors.ErrInvalidArgument
	}
	if publicHTTPURL(address.URL, s.origin) {
		return llm.MediaData{URL: address.URL}, nil
	}
	response, err := s.files.Open(ctx, ref.Media.URL, ref.ChannelID)
	if err != nil {
		if errors.Is(err, errors.ErrUnavailable) {
			return llm.MediaData{}, &llm.MediaUnread{Note: unreadNotes[model.FileErrorOffline]}
		}
		return llm.MediaData{}, err
	}
	defer response.Body.Close()
	return inline(response.Body, response.Header.Get("Content-Type"))
}

// publicHTTPURL reports whether the provider can read a URL directly.
//
// Loopback, private, and unspecified addresses are reachable only from morning's host; an external provider cannot fetch them.
// origin is morning's public origin. URLs with the same origin are treated as public because origin itself
// is the externally reachable URL declared in configuration. Relative paths cannot be passed to providers.
func publicHTTPURL(target, origin string) bool {
	u, err := url.Parse(target)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return false
	}
	if origin != "" && strings.EqualFold(u.Scheme+"://"+u.Host, strings.TrimRight(origin, "/")) {
		return true
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if ip, err := netip.ParseAddr(host); err == nil {
		return publicnet.PublicAddress(ip)
	}
	return publicnet.ValidPublicHost(host)
}

// maxInlineMediaBytes bounds source streams before allocating base64 and JSON copies.
const maxInlineMediaBytes = 50 << 20

func inline(reader io.Reader, mime string) (llm.MediaData, error) {
	data, err := io.ReadAll(io.LimitReader(reader, maxInlineMediaBytes+1))
	if err != nil {
		return llm.MediaData{}, err
	}
	if len(data) > maxInlineMediaBytes {
		return llm.MediaData{}, errors.ErrResourceExhausted.New("Inline media exceeds 50 MiB")
	}
	if mime == "" {
		mime = http.DetectContentType(data)
	}
	return llm.MediaData{Data: "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)}, nil
}
