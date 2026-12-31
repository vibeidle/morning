package channel

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/base/childprocess"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// LocalConfig describes a child owned by this morning instance. The caller owns
// configuration; StartLocal never discovers or installs executable programs.
type LocalConfig struct {
	Info    model.Channel
	Command string
	Args    []string
	Env     []string
	Dir     string
	// FileRoot confines zero-copy stdio local file resolution to one host-owned root directory;
	// empty defaults to <Dir>/files for stdio children when Dir is set.
	FileRoot string
	// Transport selects the supervision transport: empty uses local socket/yamux; "stdio" uses stdin/stdout JSON-RPC 2.0.
	Transport      string
	Stdout, Stderr io.Writer
	// RedactEnv removes nonempty custom environment values from child diagnostics.
	RedactEnv bool
	// Backoff is the initial restart delay; zero uses one second, doubling up to 30 seconds.
	Backoff time.Duration
	// Grace is the shutdown allowance before killing an unresponsive child; zero uses five seconds.
	Grace time.Duration
	// PingInterval is the periodic JSON-RPC ping interval for stdio children; zero uses 30 seconds.
	PingInterval time.Duration
}

type localChild struct {
	config         LocalConfig
	info           model.Channel
	cancel         context.CancelFunc
	done           chan struct{}
	phase, failure string // protected by Service.mu
	ready          chan struct{}
	binding        *binding // A child attempt owns its first registration or recovered binding, never a replacement.
}

// LocalStatus returns the process phase and a safe diagnostic. Unsupervised Channels
// return empty strings; failed and stopped states survive disconnection.
func (m *Service) LocalStatus(id base.ChannelID) (string, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c := m.children[id]; c != nil {
		return c.phase, c.failure
	}
	return "", ""
}

// StartLocal starts or manually restarts one stopped/failed child. Identity is
// chosen by morning and supplied to the child for ordinary registration.
func (m *Service) StartLocal(ctx context.Context, config LocalConfig) (base.ChannelID, error) {
	if config.Command == "" || config.Info.Validate() != nil || config.Backoff < 0 || config.Grace < 0 || config.PingInterval < 0 || (config.Transport != "" && config.Transport != "stdio") || (config.FileRoot != "" && (!filepath.IsAbs(config.FileRoot) || strings.ContainsRune(config.FileRoot, 0))) {
		return "", errors.ErrInvalidArgument.New("Invalid local Channel configuration.")
	}
	release, err := m.acquire(ctx, "local\x00"+config.Info.ChannelType+"\x00"+config.Info.AccountID, true)
	if err != nil {
		return "", err
	}
	defer release()
	var finishing <-chan struct{}
	m.mu.Lock()
	for _, child := range m.children {
		if child.info.ChannelType == config.Info.ChannelType && child.info.AccountID == config.Info.AccountID {
			select {
			case <-child.done:
			default:
				if child.phase == "failed" || child.phase == "stopped" {
					finishing = child.done
					break
				}
				m.mu.Unlock()
				return "", errors.ErrConflict.New("Local Channel is already running.")
			}
		}
	}
	m.mu.Unlock()
	if finishing != nil {
		select {
		case <-finishing:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	config.Args, config.Env = slices.Clone(config.Args), slices.Clone(config.Env)
	info, err := m.store.EnsureChannel(ctx, config.Info.ChannelType, config.Info.AccountID)
	if err != nil {
		return "", err
	}
	id := info.ID
	lifetime, cancel := context.WithCancel(ctx)
	child := &localChild{config: config, cancel: cancel, done: make(chan struct{}), phase: "starting", info: info}
	if child.config.Backoff == 0 {
		child.config.Backoff = time.Second
	}
	if child.config.Grace == 0 {
		child.config.Grace = 5 * time.Second
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		cancel()
		return "", errors.ErrUnavailable
	}
	if m.deleting[id] {
		m.mu.Unlock()
		cancel()
		return "", errors.ErrConflict.New("Channel is being deleted.")
	}
	if config.Transport != "stdio" && m.socketAddress == "" {
		m.mu.Unlock()
		cancel()
		return "", errors.ErrUnavailable.New("Channel socket is unavailable.")
	}
	if b := m.bindings[id]; b != nil && (b.connecting || b.alive()) {
		m.mu.Unlock()
		cancel()
		return "", errors.ErrConflict.New("Channel already has an active connection.")
	}
	if m.bindings[id] == nil && m.connectionCount() >= m.limit {
		m.mu.Unlock()
		cancel()
		return "", errors.ErrResourceExhausted
	}
	m.children[id] = child
	m.wg.Go(func() { defer close(child.done); defer cancel(); m.supervise(lifetime, child) })
	m.mu.Unlock()
	return id, nil
}

// StopLocal stops and waits for the owned child without deleting its identity.
func (m *Service) StopLocal(ctx context.Context, id base.ChannelID) error {
	m.mu.Lock()
	child := m.children[id]
	m.mu.Unlock()
	if child == nil {
		return errors.ErrNotFound
	}
	child.cancel()
	select {
	case <-child.done:
		m.localState(child, "stopped", "")
		if m.isChannelDisabled(ctx, id) {
			m.CancelOfflineTimer(id)
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *Service) localState(child *localChild, phase, failure string) {
	m.mu.Lock()
	child.phase, child.failure = phase, failure
	m.mu.Unlock()
}

// SetSocketAddress supplies the instance listener before launching children.
func (m *Service) SetSocketAddress(address string) {
	m.mu.Lock()
	m.socketAddress = address
	m.mu.Unlock()
}

// SocketAddress returns the active local Channel Unix socket address, or empty when unavailable.
func (m *Service) SocketAddress() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.socketAddress
}

// disconnectChild ends the attempt's registration ownership and readiness before releasing the lock for cleanup.
func (m *Service) disconnectChild(child *localChild) bool {
	m.mu.Lock()
	b := child.binding
	child.ready = nil
	m.mu.Unlock()
	if b != nil {
		m.remove(child.info.ID, b)
		return true
	}
	return false
}

func (m *Service) supervise(ctx context.Context, child *localChild) {
	delay := child.config.Backoff
	for crashes := 0; ; {
		started := time.Now()
		failure := m.localAttempt(ctx, child)
		m.disconnectChild(child)
		if ctx.Err() != nil {
			m.localState(child, "stopped", "")
			return
		}
		if time.Since(started) >= time.Minute {
			crashes = 0
			delay = child.config.Backoff
		}
		crashes++
		if crashes >= 5 {
			m.localState(child, "failed", failure)
			return
		}
		m.localState(child, "restarting", failure)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			m.localState(child, "stopped", "")
			return
		case <-timer.C:
		}
		delay = min(delay*2, 30*time.Second)
		m.localState(child, "starting", failure)
	}
}

func (m *Service) localAttempt(ctx context.Context, child *localChild) string {
	if child.config.Transport == "stdio" {
		return m.localStdioAttempt(ctx, child)
	}
	m.mu.Lock()
	child.binding = nil
	child.ready = make(chan struct{})
	ready, address := child.ready, m.socketAddress
	m.mu.Unlock()
	command := exec.Command(child.config.Command, child.config.Args...)
	command.Dir, command.Stdout = child.config.Dir, child.config.Stdout
	stderr := &childStderr{ctx: ctx, channel: string(child.info.ID), output: child.config.Stderr}
	if child.config.RedactEnv {
		stderr.redact = childRedactor(child.config.Env)
	}
	command.Stderr = stderr
	for _, value := range append(os.Environ(), child.config.Env...) {
		key, _, _ := strings.Cut(value, "=")
		if key != "MORNING_CHANNEL_ADDRESS" && key != "MORNING_CHANNEL_SUPERVISED" && key != "MORNING_CHANNEL_TYPE" && key != "MORNING_CHANNEL_ACCOUNT_ID" && key != "MORNING_INSTALLED_CHANNELS" {
			command.Env = append(command.Env, value)
		}
	}
	command.Env = append(command.Env, "MORNING_CHANNEL_ADDRESS="+address, "MORNING_CHANNEL_SUPERVISED=1", "MORNING_CHANNEL_TYPE="+child.info.ChannelType, "MORNING_CHANNEL_ACCOUNT_ID="+child.info.AccountID)
	if err := childprocess.Start(command); err != nil {
		return "Could not start the local Channel process."
	}
	disconnectGrace := child.config.Grace / 2
	signalGrace := child.config.Grace - disconnectGrace
	attemptCtx, cancelAttempt := context.WithCancel(context.Background())
	defer cancelAttempt()
	exited := make(chan error, 1)
	go func() {
		_, err := childprocess.Wait(command, attemptCtx.Done(), signalGrace)
		exited <- err
	}()
	waited := false
	defer func() {
		wasConnected := m.disconnectChild(child)
		if !waited {
			if wasConnected && disconnectGrace > 0 {
				timer := time.NewTimer(disconnectGrace)
				select {
				case <-exited:
					timer.Stop()
					waited = true
				case <-timer.C:
				}
			}
			cancelAttempt()
			if !waited {
				<-exited
			}
		} else {
			cancelAttempt()
		}
		stderr.flush()
	}()
	startup := time.NewTimer(15 * time.Second)
	defer startup.Stop()
	for {
		select {
		case <-ctx.Done():
			return ""
		case <-exited:
			waited = true
			stderr.flush()
			if failure := stderr.Failure(); failure != "" {
				return failure
			}
			return "Local Channel exited unexpectedly."
		case <-ready:
			ready = nil
			startup.Stop()
		case <-startup.C:
			return "Local Channel registration timed out."
		}
	}
}
