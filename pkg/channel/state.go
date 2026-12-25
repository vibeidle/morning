package channel

import (
	stderrors "errors"
	"net/http"
	"time"

	channelhttp "github.com/vibeidle/morning/pkg/channel/http"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/tunnel"
)

// ConnectionPhase is a displayable phase of the connection between a Channel and morning.
type ConnectionPhase string

const (
	// PhaseConnecting is set only on each Run's first connection attempt; retries retain the latest failure phase
	// (conflict, offline, or auth_failed) until the connection succeeds or Run ends.
	PhaseConnecting ConnectionPhase = "connecting"
	// PhaseOnline means the local or remote connection is established and calls are available.
	PhaseOnline ConnectionPhase = "online"
	// PhaseConflict means morning found an active instance of the same identity (registration or handshake 409).
	PhaseConflict ConnectionPhase = "conflict"
	// PhaseAuthFailed means registration, heartbeat, or tunnel handshake was rejected with 401/403.
	PhaseAuthFailed ConnectionPhase = "auth_failed"
	// PhaseOffline means not connected yet or the latest failure was a network/transport error.
	PhaseOffline ConnectionPhase = "offline"
)

// ConnectionState is a point-in-time connection snapshot without credentials, remote bodies, or peer locations.
type ConnectionState struct {
	// Phase is the current phase; offline after creation and before the first Run.
	Phase ConnectionPhase
	// Error is the latest safe failure summary; empty on entering connecting or online.
	Error string
	// ChangedAt is when the current Phase was entered; zero if never run.
	ChangedAt time.Time
	// ErrorAt is the latest failure time; zero if no failure has occurred.
	ErrorAt time.Time
}

// State returns a connection snapshot and is safe to call concurrently.
func (r *Service) State() ConnectionState {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state
}

// finishRun finalizes state when Run is normally canceled or ends: the tunnel is gone, so online or connecting cannot still be reported.
// auth_failed is the terminal diagnostic for authentication rejection and retains the phase, summary, and failure time; other cases become offline
// and clear the current failure summary (ErrorAt still retains the latest failure time), so normal shutdown is not displayed as a fault.
func (r *Service) finishRun() {
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.state.Phase == PhaseAuthFailed {
		return
	}
	if r.state.Phase != PhaseOffline {
		r.state.Phase = PhaseOffline
		r.state.ChangedAt = now
	}
	r.state.Error = ""
}

// setConnectionState updates the phase; failed indicates this call records a failure time.
func (r *Service) setConnectionState(phase ConnectionPhase, summary string, failed bool) {
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.state.Phase != phase || r.state.ChangedAt.IsZero() {
		r.state.Phase = phase
		r.state.ChangedAt = now
	}
	r.state.Error = summary
	if failed {
		r.state.ErrorAt = now
	}
}

// connectionFailure classifies a connection error into a displayable phase and fixed safe summary without reflecting remote bodies.
func connectionFailure(err error) (ConnectionPhase, string) {
	if status, ok := stderrors.AsType[*channelhttp.StatusError](err); ok {
		if phase, summary, ok := statusFailure(status.Status); ok {
			return phase, summary
		}
	}
	if handshake, ok := stderrors.AsType[*tunnel.HandshakeError](err); ok {
		if phase, summary, ok := statusFailure(handshake.StatusCode); ok {
			return phase, summary
		}
	}
	switch {
	case errors.Is(err, errors.ErrUnauthenticated), errors.Is(err, errors.ErrPermissionDenied):
		return PhaseAuthFailed, "morning rejected the Channel credentials."
	case errors.Is(err, errors.ErrInvalidArgument):
		return PhaseOffline, "Channel configuration is invalid."
	default:
		return PhaseOffline, "morning is unreachable."
	}
}

// statusFailure maps conflict and authentication statuses to phases; other statuses return ok=false.
func statusFailure(status int) (ConnectionPhase, string, bool) {
	switch status {
	case http.StatusConflict:
		return PhaseConflict, "Channel is already connected by another instance.", true
	case http.StatusUnauthorized, http.StatusForbidden:
		return PhaseAuthFailed, "morning rejected the Channel credentials.", true
	default:
		return "", "", false
	}
}
