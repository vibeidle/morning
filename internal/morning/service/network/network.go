// Package network owns the persisted HTTP gateway configuration (enabled, port, local/LAN scope) and effective public/LAN URLs.
package network

import (
	"context"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// Settings supplies instance persistence.
type Settings interface {
	Get(context.Context, string) (string, error)
	GetBool(context.Context, string, bool) (bool, error)
	SetMany(context.Context, map[string]string) error
}

// Listener prepares a new listener before committing settings and retiring the old one.
type Listener interface {
	Rebind(context.Context, string, func() error) error
	StopListener(context.Context, func() error) error
}

type listeningChecker interface {
	Listening() bool
}

// Service serializes gateway updates; readers observe only successfully applied state.
type Service struct {
	mu              sync.Mutex
	state           atomic.Pointer[model.LANSharing]
	settings        Settings
	listener        Listener
	hostAddrs       func() []ifaceAddr
	addr, publicURL string
}

// New restores gateway configuration without overriding deployment-owned addresses or blocking startup on LAN address discovery.
func New(ctx context.Context, settings Settings, addr, publicURL string, explicit, desktopMode bool) (*Service, error) {
	s := &Service{
		settings:  settings,
		hostAddrs: systemInterfaceAddrs,
		addr:      addr,
		publicURL: strings.TrimRight(publicURL, "/"),
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return nil, err
	}
	if !explicit {
		rawPort, err := settings.Get(ctx, "httpPort")
		if err == nil {
			if parsed, perr := strconv.Atoi(strings.TrimSpace(rawPort)); perr == nil && parsed >= 1 && parsed <= 65535 {
				port = parsed
			}
		} else if !errors.Is(err, errors.ErrNotFound) {
			return nil, err
		}
	}
	enabled, err := settings.GetBool(ctx, "lanSharing", false)
	if err != nil {
		return nil, err
	}
	state := model.LANSharing{
		Enabled:  enabled,
		Port:     port,
		ReadOnly: explicit,
	}
	switch {
	case explicit:
		state.HTTPEnabled = true
		state.CanToggleHTTP = false
		state.Reason = "MORNING_HTTP_ADDR fixes the HTTP listener; change the environment and restart to use the sharing switch."
		state.Enabled = host != "localhost" && !net.ParseIP(host).IsLoopback()
	case !desktopMode:
		state.HTTPEnabled = true
		state.CanToggleHTTP = false
	default:
		httpEnabled, err := settings.GetBool(ctx, "httpEnabled", false)
		if err != nil {
			return nil, err
		}
		state.HTTPEnabled = httpEnabled
		state.CanToggleHTTP = true
	}
	s.state.Store(&state)
	return s, nil
}

// SetListener connects the HTTP lifecycle before accepting administrator operations.
func (s *Service) SetListener(listener Listener) { s.listener = listener }

// State returns effective state, deriving current LAN and public URLs on demand without blocking on missing interfaces.
func (s *Service) State() model.LANSharing {
	state := *s.state.Load()
	state.PublicURL, state.LANURLs = s.resolveOrigins(state)
	state.PublicURLExplicit = s.publicURL != ""
	return state
}

// PublicURL returns the current origin for newly generated links.
func (s *Service) PublicURL() string { return s.State().PublicURL }

// Addr returns the restored listener address for startup.
func (s *Service) Addr() string {
	state := *s.state.Load()
	if state.ReadOnly {
		return s.addr
	}
	return s.address(state.Enabled, state.Port)
}

func (s *Service) address(enabled bool, port int) string {
	host := "127.0.0.1"
	if enabled {
		host = "0.0.0.0"
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

func (s *Service) resolveOrigins(state model.LANSharing) (string, []string) {
	if !state.HTTPEnabled {
		return "", nil
	}
	portStr := strconv.Itoa(state.Port)
	host, _, _ := net.SplitHostPort(s.addr)
	if !state.Enabled {
		if s.publicURL != "" {
			return s.publicURL, nil
		}
		if isWildcardHost(host) {
			host = "127.0.0.1"
		}
		return "http://" + net.JoinHostPort(host, portStr), nil
	}
	if s.publicURL != "" {
		if isLoopbackOrigin(s.publicURL) {
			return s.publicURL, nil
		}
		return s.publicURL, []string{s.publicURL}
	}
	if state.ReadOnly && !isWildcardHost(host) {
		origin := "http://" + net.JoinHostPort(host, portStr)
		return origin, []string{origin}
	}
	hosts := lanHostsAt(s.hostAddrs())
	if len(hosts) == 0 {
		return "http://" + net.JoinHostPort("127.0.0.1", portStr), nil
	}
	lanURLs := make([]string, len(hosts))
	for i, h := range hosts {
		lanURLs[i] = "http://" + net.JoinHostPort(h, portStr)
	}
	return lanURLs[0], lanURLs
}

// SetEnabled toggles local vs LAN scope; bind or persistence failures preserve the previous listener and state.
func (s *Service) SetEnabled(ctx context.Context, enabled bool) error {
	return s.SetConfig(ctx, model.NetworkPatch{Enabled: &enabled})
}

// SetConfig applies and persists a partial gateway configuration change atomically with the TCP listener.
func (s *Service) SetConfig(ctx context.Context, patch model.NetworkPatch) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := *s.state.Load()
	if state.ReadOnly {
		return errors.ErrConflict.New(state.Reason)
	}
	if patch.HTTPEnabled != nil && !*patch.HTTPEnabled && !state.CanToggleHTTP {
		return errors.ErrConflict.New("HTTP gateway cannot be disabled in server mode.")
	}
	if patch.Port != nil && (*patch.Port < 1 || *patch.Port > 65535) {
		return errors.ErrInvalidArgument.New("Port must be between 1 and 65535.")
	}
	nextEnabled := state.Enabled
	if patch.Enabled != nil {
		nextEnabled = *patch.Enabled
	}
	nextHTTPEnabled := state.HTTPEnabled
	if patch.HTTPEnabled != nil {
		nextHTTPEnabled = *patch.HTTPEnabled
	}
	nextPort := state.Port
	if patch.Port != nil {
		nextPort = *patch.Port
	}
	updates := make(map[string]string, 3)
	if patch.Enabled != nil && nextEnabled != state.Enabled {
		updates["lanSharing"] = strconv.FormatBool(nextEnabled)
	}
	if patch.HTTPEnabled != nil && nextHTTPEnabled != state.HTTPEnabled {
		updates["httpEnabled"] = strconv.FormatBool(nextHTTPEnabled)
	}
	if patch.Port != nil && nextPort != state.Port {
		updates["httpPort"] = strconv.Itoa(nextPort)
	}
	commit := func() error {
		if len(updates) > 0 {
			if err := s.settings.SetMany(ctx, updates); err != nil {
				return err
			}
		}
		next := state
		next.Enabled = nextEnabled
		next.HTTPEnabled = nextHTTPEnabled
		next.Port = nextPort
		s.state.Store(&next)
		return nil
	}
	if !nextHTTPEnabled {
		if state.HTTPEnabled {
			if s.listener == nil {
				return errors.ErrUnavailable.New("HTTP listener is not running.")
			}
			return s.listener.StopListener(ctx, commit)
		}
		return commit()
	}
	if s.listener == nil {
		return errors.ErrUnavailable.New("HTTP listener is not running.")
	}
	listening := true
	if checker, ok := s.listener.(listeningChecker); ok {
		listening = checker.Listening()
	}
	if state.HTTPEnabled && nextEnabled == state.Enabled && nextPort == state.Port && listening {
		return nil
	}
	return s.listener.Rebind(ctx, s.address(nextEnabled, nextPort), commit)
}
