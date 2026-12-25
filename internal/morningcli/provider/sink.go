package provider

import (
	"context"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/store"
)

// Publisher receives live message.created / message.updated wire snapshots from transient in-memory projections.
type Publisher interface {
	Publish(ctx context.Context, source, ownerID string, kind store.EventKind, snapshot []byte) error
}

// EventDecisionInput is the input to the M2 single unified event safety rule.
type EventDecisionInput struct {
	Online             bool
	OnlineAt           time.Time
	BaselineGenMatch   bool
	ConnectionCaughtUp bool
	OldArchive         bool
	Orphan             bool
	OldExists          bool
	OldVersion         [8]byte
	NewVersion         [8]byte
	SourceTime         time.Time
}

// DecideEvent implements the M2 single unified event safety formula:
//
//	canEmit := online && baselineGenMatch && connectionCaughtUp && !oldArchive && !orphan
//	created := canEmit && !oldRowExists && (sourceTime.IsZero() || !sourceTime.Before(onlineAt))
//	updated := canEmit && oldRowExists && contentVersionChanged
func DecideEvent(in EventDecisionInput) store.EventKind {
	canEmit := in.Online && in.BaselineGenMatch && in.ConnectionCaughtUp && !in.OldArchive && !in.Orphan
	if !canEmit {
		return store.EventNone
	}
	if !in.OldExists {
		if in.SourceTime.IsZero() || !in.SourceTime.Before(in.OnlineAt) {
			return store.EventCreated
		}
		return store.EventNone
	}
	if in.OldVersion != in.NewVersion {
		return store.EventUpdated
	}
	return store.EventNone
}

// Sink enforces the M2 unified event safety protocol across cold builds, rebuilds, offline catch-up,
// every reconnect catch-up, backup imports, unreadable-dir recovery, orphan suppression, and live updates.
// Caught-up state is strictly bound to the connection epoch of a completed full pass (M2).
type Sink struct {
	store     *store.Store
	logger    zerolog.Logger
	online    func() bool
	onlineAt  func() time.Time
	publisher Publisher

	mu               sync.Mutex
	baselineGenMatch map[string]bool
	caughtUp         map[string]bool
	caughtUpEpoch    map[string]time.Time
}

// NewSink creates an M2-compliant event sink; nil online means offline (no events published).
func NewSink(st *store.Store, logger zerolog.Logger, online func() bool, onlineAt func() time.Time, publisher Publisher) *Sink {
	if online == nil {
		online = func() bool { return false }
	}
	if onlineAt == nil {
		onlineAt = func() time.Time { return time.Time{} }
	}
	return &Sink{
		store:            st,
		logger:           logger,
		online:           online,
		onlineAt:         onlineAt,
		publisher:        publisher,
		baselineGenMatch: make(map[string]bool),
		caughtUp:         make(map[string]bool),
		caughtUpEpoch:    make(map[string]time.Time),
	}
}

// BeginPass inspects current baseline generation and captures the pass's connection epoch token.
// Any disconnect or reconnect epoch change clears caught-up state so catch-up runs silently.
func (s *Sink) BeginPass(ctx context.Context, agent string) (scan.PassToken, error) {
	baseline, found, err := s.store.Baseline(ctx, agent)
	if err != nil {
		return scan.PassToken{}, err
	}
	genMatch := found && baseline.Generation == s.store.Generation()
	isOnline := s.online()
	at := s.onlineAt()

	s.mu.Lock()
	defer s.mu.Unlock()
	s.baselineGenMatch[agent] = genMatch
	if !isOnline || !s.caughtUp[agent] || !at.Equal(s.caughtUpEpoch[agent]) {
		s.caughtUp[agent] = false
		s.caughtUpEpoch[agent] = time.Time{}
	}
	return scan.PassToken{Online: isOnline, Epoch: at}, nil
}

// CanEmit reports whether live event emission is currently active for agent.
// It NEVER advances or mutates caughtUpEpoch mid-pass (M2).
func (s *Sink) CanEmit(agent string) bool {
	if !s.online() {
		s.mu.Lock()
		s.caughtUp[agent] = false
		s.caughtUpEpoch[agent] = time.Time{}
		s.mu.Unlock()
		return false
	}
	at := s.onlineAt()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.baselineGenMatch[agent] && s.caughtUp[agent] && at.Equal(s.caughtUpEpoch[agent])
}

// NeedsCatchUp reports whether agent is online and requires a silent full sweep for the current connection epoch (M2).
func (s *Sink) NeedsCatchUp(agent string) bool {
	if !s.online() {
		return false
	}
	at := s.onlineAt()
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.baselineGenMatch[agent] || !s.caughtUp[agent] || !at.Equal(s.caughtUpEpoch[agent])
}

// Emit applies the M2 single rule to committed MessageDiffs and publishes live events using transient snapshots.
func (s *Sink) Emit(ctx context.Context, agent string, diffs []store.MessageDiff) {
	if len(diffs) == 0 || s.publisher == nil {
		return
	}
	isOnline := s.online()
	if !isOnline {
		s.mu.Lock()
		s.caughtUp[agent] = false
		s.caughtUpEpoch[agent] = time.Time{}
		s.mu.Unlock()
		return
	}
	at := s.onlineAt()

	s.mu.Lock()
	genMatch := s.baselineGenMatch[agent]
	caughtUp := s.caughtUp[agent] && at.Equal(s.caughtUpEpoch[agent])
	s.mu.Unlock()
	if !genMatch || !caughtUp {
		return
	}

	for _, d := range diffs {
		kind := DecideEvent(EventDecisionInput{
			Online:             isOnline,
			OnlineAt:           at,
			BaselineGenMatch:   genMatch,
			ConnectionCaughtUp: caughtUp,
			OldArchive:         d.OldArchive,
			Orphan:             d.Orphan,
			OldExists:          d.OldExists,
			OldVersion:         d.OldVersion,
			NewVersion:         d.NewVersion,
			SourceTime:         d.SourceTime,
		})
		if kind == store.EventNone || len(d.TransientSnapshot) == 0 {
			continue
		}
		if err := s.publisher.Publish(ctx, agent, d.OwnerID, kind, d.TransientSnapshot); err != nil {
			s.logger.Warn().
				Str("event", "publish_failed").
				Str("agent", agent).
				Str("kind", eventName(kind)).
				Msg("Could not publish a message event")
		}
	}
}

// CompletePass establishes event_baselines (if missing or old generation) once all initial groups have been attempted,
// and marks the current online connection epoch as caught up ONLY if the pass began and completed in the SAME online epoch (M2).
func (s *Sink) CompletePass(ctx context.Context, agent string, token scan.PassToken, full bool) error {
	if !full {
		return nil
	}
	if err := s.store.EnsureBaseline(ctx, agent); err != nil {
		return err
	}
	isOnline := s.online()
	at := s.onlineAt()

	s.mu.Lock()
	defer s.mu.Unlock()
	s.baselineGenMatch[agent] = true
	if token.Online && isOnline && token.Epoch.Equal(at) {
		s.caughtUp[agent] = true
		s.caughtUpEpoch[agent] = at
	}
	return nil
}

func eventName(kind store.EventKind) string {
	switch kind {
	case store.EventCreated:
		return "created"
	case store.EventUpdated:
		return "updated"
	default:
		return "none"
	}
}
