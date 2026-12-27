// Package link manages authenticated instance connections independently of Channel registration.
package link

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/tunnel"
)

const (
	// Version is the instance link protocol, independent of the application and Channel versions.
	Version = "morning-link/1"
	// Path is the standalone WebSocket endpoint; no Channel middleware applies.
	Path = "/api/link"
	// IdentityHeader carries base64url JSON to preserve Unicode names in HTTP headers.
	IdentityHeader = model.LinkIdentityHeader
	// ReasonHeader carries a structured handshake refusal reason (e.g. peer_paused) distinct from 401/403/409.
	ReasonHeader = model.LinkReasonHeader
	// KeyRestrictedHeader carries key visibility restriction outside X-Morning-Link JSON for wire compatibility.
	KeyRestrictedHeader = model.LinkKeyRestrictedHeader
	// CapabilitiesHeader carries comma-separated optional wire capabilities outside X-Morning-Link JSON.
	CapabilitiesHeader = model.LinkCapabilitiesHeader
	// CapabilityChannelIcon advertises support for optional channel icon fields in /channels and /offers payloads.
	CapabilityChannelIcon = model.LinkCapabilityChannelIcon
	// LocalCapabilities is the comma-separated capability list advertised by this build during /api/link handshakes.
	LocalCapabilities = CapabilityChannelIcon
	// ReasonPeerPaused indicates the accepting peer has paused this inbound link.
	ReasonPeerPaused = model.LinkReasonPeerPaused
)

// Identity is the bounded handshake value exchanged in both upgrade headers.
type Identity struct {
	// ID identifies the sender for the entire connection.
	ID base.MorningID `json:"id"`
	// Name is the sender's current owner-set name.
	Name string `json:"name"`
	// Version must match exactly.
	Version string `json:"version"`
	// Target pins the expected accepting identity on reconnect; empty on first contact.
	Target base.MorningID `json:"target,omitempty"`
	// AcceptsShares reports whether the accepting side's credential allows the dialer to share channels (admin || morningAccess).
	AcceptsShares *bool `json:"acceptsShares,omitempty"`
	// KeyRestricted reports whether the authenticated key has non-admin (restricted) channel visibility.
	// Populated from KeyRestrictedHeader (never serialized into X-Morning-Link JSON) so older dialers remain compatible.
	KeyRestricted *bool `json:"-"`
	// SupportsChannelIcon reports whether the peer advertised CapabilityChannelIcon in CapabilitiesHeader.
	// Never serialized into X-Morning-Link JSON so baseline peers with RejectUnknownMembers remain compatible.
	SupportsChannelIcon bool `json:"-"`
}

// IdentityChangedError reports that a configured outbound URL now serves a different morningID,
// carrying the discovered candidate identity so the administrator can confirm replacement.
type IdentityChangedError = model.LinkIdentityChangedError

// EncodeIdentity produces an HTTP-safe handshake header.
func EncodeIdentity(v Identity) string {
	raw, _ := json.Marshal(v)
	return base64.RawURLEncoding.EncodeToString(raw)
}

// DecodeIdentity checks the protocol boundary before using any claimed identity.
func DecodeIdentity(raw string) (Identity, error) {
	var v Identity
	if len(raw) > 8192 {
		return v, errors.ErrInvalidArgument.New("Invalid link identity.")
	}
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || json.Unmarshal(data, &v, json.RejectUnknownMembers(true)) != nil || v.ID.Validate() != nil || !model.ValidReferenceName(v.Name) || len(v.Version) == 0 || len(v.Version) > 128 || strings.ContainsFunc(v.Version, func(r rune) bool { return r < 32 || r == 127 }) || v.Target != "" && v.Target.Validate() != nil {
		return Identity{}, errors.ErrInvalidArgument.New("Invalid link identity.")
	}
	return v, nil
}

func checkIdentity(local, remote Identity) error {
	if local.Version != remote.Version {
		return &model.LinkProtocolMismatchError{
			LocalVersion:  local.Version,
			RemoteVersion: remote.Version,
			Cause:         model.ErrLinkProtocolMismatch.Wrap(errors.ErrConflict, fmt.Sprintf("Link protocol mismatch: local %s, remote %s.", local.Version, remote.Version)),
		}
	}
	if local.ID == remote.ID {
		return model.ErrLinkSelf.Wrap(errors.ErrConflict, "An instance cannot link to itself.")
	}
	if remote.Target != "" && remote.Target != local.ID {
		return model.ErrLinkIdentityChanged.Wrap(errors.ErrConflict, "The URL now identifies a different instance.")
	}
	return nil
}

func inboundConflictMessage(id base.MorningID) string {
	return fmt.Sprintf("Instance %s is already held by a connected link; this may come from a copied configuration.", id)
}

func normalizeURL(address string) (string, error) {
	u, err := url.Parse(address)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" && u.Path != "/" {
		return "", errors.ErrInvalidArgument.New("An HTTP(S) instance origin without credentials, query or path is required.")
	}
	u.Path = ""
	u.Host = strings.ToLower(u.Host)
	return u.String(), nil
}

// handshakeTransport retains only the peer identity and reason headers, never credentials or response bodies.
type handshakeTransport struct {
	base          *http.Transport
	identity      string
	reason        string
	keyRestricted string
	capabilities  string
}

func (t *handshakeTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	response, err := t.base.RoundTrip(r)
	if response != nil {
		t.identity = response.Header.Get(IdentityHeader)
		t.reason = response.Header.Get(ReasonHeader)
		t.keyRestricted = response.Header.Get(KeyRestrictedHeader)
		t.capabilities = response.Header.Get(CapabilitiesHeader)
	}
	return response, err
}

func hasCapabilityHeader(raw, target string) bool {
	for part := range strings.SplitSeq(raw, ",") {
		if strings.EqualFold(strings.TrimSpace(part), target) {
			return true
		}
	}
	return false
}

func parseKeyRestrictedHeader(raw string) *bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true":
		v := true
		return &v
	case "false":
		v := false
		return &v
	default:
		return nil
	}
}

func (s *Service) dial(ctx context.Context, row model.Morning) (*tunnel.Session, Identity, error) {
	local, err := s.identity(ctx)
	if err != nil {
		return nil, Identity{}, err
	}
	local.Target = row.ID
	headers := http.Header{
		"Authorization":    {"Bearer " + row.Key},
		IdentityHeader:     {EncodeIdentity(local)},
		CapabilitiesHeader: {LocalCapabilities},
	}
	transport := &handshakeTransport{base: &http.Transport{MaxResponseHeaderBytes: 16 << 10}}
	defer transport.base.CloseIdleConnections()
	session, err := tunnel.DialClient(ctx, &http.Client{Transport: transport}, row.URL+Path, headers)
	remote, decodeErr := DecodeIdentity(transport.identity)
	if decodeErr == nil {
		remote.KeyRestricted = parseKeyRestrictedHeader(transport.keyRestricted)
		remote.SupportsChannelIcon = hasCapabilityHeader(transport.capabilities, CapabilityChannelIcon)
		if mismatch := checkIdentity(local, remote); mismatch != nil {
			if session != nil {
				_ = session.Close()
			}
			return nil, remote, mismatch
		}
		if row.ID != "" && remote.ID != row.ID {
			if session != nil {
				_ = session.Close()
			}
			return nil, remote, &IdentityChangedError{
				Candidate: model.RemoteIdentityCandidate{
					PreviousMorningID: row.ID,
					NewMorningID:      remote.ID,
					NewMorningName:    remote.Name,
					URL:               row.URL,
					KeyValid:          remote.AcceptsShares != nil,
					KeyRestricted:     remote.KeyRestricted != nil && *remote.KeyRestricted,
					ProbeStatus:       model.ReplaceProbeStatusUnreachable,
					MatchedChannels:   []model.RemoteIdentityMatchedChannel{},
					CleanableChannels: []model.RemoteIdentityCleanableChannel{},
				},
				Cause: model.ErrLinkIdentityChanged.Wrap(errors.ErrConflict, "The URL now identifies a different instance."),
			}
		}
	}
	if err != nil {
		if transport.reason == ReasonPeerPaused {
			return nil, remote, model.ErrLinkPaused.Wrap(errors.ErrUnavailable, "The remote device has paused this connection.")
		}
		if refused, ok := errors.AsType[*tunnel.HandshakeError](err); ok {
			switch refused.StatusCode {
			case 401:
				return nil, remote, errors.ErrUnauthenticated.New("Remote refused the link (HTTP 401); update its key.")
			case 403:
				return nil, remote, errors.ErrPermissionDenied.New("Remote refused the link (HTTP 403); update its key.")
			case 409:
				return nil, remote, errors.ErrConflict.Wrap(err, "Remote refused the link (HTTP 409): "+inboundConflictMessage(local.ID))
			case http.StatusLocked:
				return nil, remote, model.ErrLinkPaused.Wrap(errors.ErrUnavailable, "The remote device has paused this connection.")
			}
		}
		return nil, remote, errors.ErrUnavailable.New("Cannot connect to the remote instance.")
	}
	if decodeErr != nil {
		_ = session.Close()
		return nil, remote, errors.ErrConflict.New("Remote returned an invalid link identity.")
	}
	return session, remote, nil
}

// probeHandshake performs a side-effect-free HTTP GET /api/link (without WebSocket upgrade) carrying Target=targetID
// so the remote reports its current identity and key validity (AcceptsShares != nil) without establishing a tunnel or persisting a peer row.
func (s *Service) probeHandshake(ctx context.Context, targetID base.MorningID, address, key string) (Identity, error) {
	local, err := s.identity(ctx)
	if err != nil {
		return Identity{}, err
	}
	local.Target = targetID
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	transport := &http.Transport{MaxResponseHeaderBytes: 16 << 10}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport:     transport,
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, address+Path, nil)
	if err != nil {
		return Identity{}, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set(IdentityHeader, EncodeIdentity(local))
	req.Header.Set(CapabilitiesHeader, LocalCapabilities)
	resp, err := client.Do(req)
	if err != nil {
		return Identity{}, errors.ErrUnavailable.New("Cannot connect to the remote instance.")
	}
	header := resp.Header.Get(IdentityHeader)
	keyRestrictedHeader := resp.Header.Get(KeyRestrictedHeader)
	capabilitiesHeader := resp.Header.Get(CapabilitiesHeader)
	drainResponseBody(resp.Body)
	remote, decodeErr := DecodeIdentity(header)
	if decodeErr != nil {
		if resp.StatusCode >= 500 {
			return Identity{}, errors.ErrUnavailable.New("Cannot connect to the remote instance.")
		}
		return Identity{}, errors.ErrConflict.New("Remote returned an invalid link identity.")
	}
	remote.KeyRestricted = parseKeyRestrictedHeader(keyRestrictedHeader)
	remote.SupportsChannelIcon = hasCapabilityHeader(capabilitiesHeader, CapabilityChannelIcon)
	if local.Version != remote.Version {
		return remote, &model.LinkProtocolMismatchError{
			LocalVersion:  local.Version,
			RemoteVersion: remote.Version,
			Cause:         model.ErrLinkProtocolMismatch.Wrap(errors.ErrConflict, fmt.Sprintf("Link protocol mismatch: local %s, remote %s.", local.Version, remote.Version)),
		}
	}
	if local.ID == remote.ID {
		return remote, model.ErrLinkSelf.Wrap(errors.ErrConflict, "An instance cannot link to itself.")
	}
	return remote, nil
}
