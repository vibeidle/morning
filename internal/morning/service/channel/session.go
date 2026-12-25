package channel

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/rs/zerolog"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// Authenticate checks the live key, Channel ownership and installation fingerprint before recovery.
// Recovery rechecks authorization under the account's registration lock so it cannot reinstall a replaced fingerprint.
func (m *Service) Authenticate(ctx context.Context, authorization string, socket bool, id base.ChannelID, finger string) (base.ChannelID, error) {
	if !socket {
		if m.access == nil {
			return "", errors.ErrUnauthenticated
		}
		if _, err := m.access.ChannelAccess(ctx, authorization); err != nil {
			return "", err
		}
	}
	if id.Validate() != nil {
		return "", errors.ErrBadRequest.New("X-Channel-ID header required.")
	}
	if finger == "" {
		return "", errors.ErrBadRequest.New("X-Finger header required.")
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return "", errors.ErrUnavailable
	}
	if b := m.bindings[id]; b != nil {
		info := b.info
		matches := info.Finger == finger
		m.mu.Unlock()
		if err := m.checkAccess(ctx, info, authorization, socket); err != nil {
			return "", err
		}
		if !matches {
			return "", errors.ErrUnauthenticated
		}
		return id, nil
	}
	m.mu.Unlock()
	if m.load == nil {
		return "", errors.ErrUnauthenticated
	}
	info, err := m.load(ctx, string(id))
	if err != nil {
		if errors.Is(err, errors.ErrNotFound) {
			return "", errors.ErrUnauthenticated
		}
		return "", err
	}
	if err := m.checkAccess(ctx, info, authorization, socket); err != nil {
		return "", err
	}
	if info.Finger != finger {
		return "", errors.ErrUnauthenticated
	}
	release, err := m.acquire(ctx, "register\x00"+info.ChannelType+"\x00"+info.AccountID, true)
	if err != nil {
		return "", err
	}
	defer release()
	info, err = m.load(ctx, string(id))
	if err != nil {
		if errors.Is(err, errors.ErrNotFound) {
			return "", errors.ErrUnauthenticated
		}
		return "", err
	}
	if err := m.checkAccess(ctx, info, authorization, socket); err != nil {
		return "", err
	}
	if info.Finger != finger {
		return "", errors.ErrUnauthenticated
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return "", errors.ErrUnavailable
	}
	if b := m.bindings[id]; b != nil {
		if b.info.Finger != finger {
			return "", errors.ErrUnauthenticated
		}
		return id, nil
	}
	if m.connectionCount() >= m.limit {
		return "", errors.ErrResourceExhausted
	}
	lifetime, cancel := context.WithCancel(zerolog.Ctx(ctx).WithContext(context.Background()))
	m.bindings[id] = &binding{info: info, socket: socket, authorization: authorization, heartbeat: time.Now(), ctx: lifetime, cancel: cancel}
	return id, nil
}

// SetHandler serves Channel-originated HTTP on an authenticated reverse connection.
// Call during assembly, before accepting connections.
func (m *Service) SetHandler(handler http.Handler) { m.mu.Lock(); m.handler = handler; m.mu.Unlock() }

// GetBoundInfo identifies a tunnel request from its server-owned context.
func (m *Service) GetBoundInfo(ctx context.Context) (model.Channel, bool) {
	b, ok := ctx.Value(sessionKey{}).(*binding)
	if !ok {
		return model.Channel{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.bindings[b.info.ID] != b || b.ctx.Err() != nil {
		return model.Channel{}, false
	}
	return b.info, true
}

// HeartbeatContext refreshes an already authenticated HTTP or reverse-tunnel binding.
func (m *Service) HeartbeatContext(ctx context.Context) error {
	b, ok := ctx.Value(sessionKey{}).(*binding)
	if !ok {
		return errors.ErrUnauthenticated
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.bindings[b.info.ID] != b || b.ctx.Err() != nil {
		return errors.ErrUnauthenticated
	}
	if time.Since(b.heartbeat) >= HeartbeatTimeout {
		b.tasks = nil
	}
	b.heartbeat = time.Now()
	return nil
}

// checkAccess never treats the installation fingerprint as a credential.
func (m *Service) checkAccess(ctx context.Context, info model.Channel, authorization string, socket bool) error {
	if socket {
		return nil
	}
	if m.access == nil {
		return errors.ErrUnauthenticated
	}
	p, err := m.access.ChannelAccess(ctx, authorization)
	if err != nil {
		return err
	}
	if !p.IsAdmin() && p.APIKeyID != string(info.Accessor) {
		return errors.ErrPermissionDenied
	}
	return nil
}

type connectionCredentials struct {
	authorization string
	socket        bool
}
type credentialsKey struct{}

// WithRequest authenticates a direct Channel request and pins its registration for the handler.
func (m *Service) WithRequest(ctx context.Context, authorization string, socket bool, id base.ChannelID, finger string, fn func(context.Context, model.Channel) error) error {
	if _, err := m.Authenticate(ctx, authorization, socket, id, finger); err != nil {
		return err
	}
	ctx = context.WithValue(ctx, credentialsKey{}, connectionCredentials{authorization, socket})
	return m.WithSession(ctx, id, finger, fn)
}

// AuthorizeBound rechecks the credential of a reverse connection for every incoming request, including files.
func (m *Service) AuthorizeBound(ctx context.Context) error {
	b, ok := ctx.Value(sessionKey{}).(*binding)
	if !ok {
		return nil
	}
	m.mu.Lock()
	valid := !m.closed && m.bindings[b.info.ID] == b && b.ctx.Err() == nil
	info, authorization, socket := b.info, b.authorization, b.socket
	m.mu.Unlock()
	if !valid {
		return errors.ErrUnauthenticated
	}
	return m.checkAccess(ctx, info, authorization, socket)
}

// revalidate closes revoked connections even when clients keep sending traffic or stop sending heartbeats.
// Credential scans do not wait for commit cleanup on disconnected bindings.
func (m *Service) revalidate() {
	m.mu.Lock()
	values := make(map[base.ChannelID]*binding, len(m.bindings))
	for id, b := range m.bindings {
		if !b.socket && b.ctx.Err() == nil {
			values[id] = b
		}
	}
	m.mu.Unlock()
	var checks sync.WaitGroup
	for id, b := range values {
		checks.Go(func() {
			m.mu.Lock()
			info, authorization, socket := b.info, b.authorization, b.socket
			m.mu.Unlock()
			ctx, cancel := context.WithTimeout(b.ctx, HeartbeatInterval)
			err := m.checkAccess(ctx, info, authorization, socket)
			cancel()
			if err != nil {
				m.mu.Lock()
				m.disconnect(id, b)
				m.mu.Unlock()
			}
		})
	}
	checks.Wait()
}
