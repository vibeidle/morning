package link

import (
	"context"
	"slices"
	"time"

	"github.com/rs/zerolog"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

const (
	permissionRead     uint64 = 1
	permissionWrite    uint64 = 2
	permissionAll             = permissionRead | permissionWrite
	generationLifetime        = 60 * time.Second
)

type ownerGenerations struct {
	newest time.Time
	starts map[time.Time]time.Duration
}

// admitGeneration runs under mu. A duplicate on any connection keeps its first receipt.
func (s *Service) admitGeneration(owner base.MorningID, stamp time.Time) bool {
	g := s.generations[owner]
	if g == nil {
		g = &ownerGenerations{starts: make(map[time.Time]time.Duration)}
		s.generations[owner] = g
	}
	now := s.config.Elapsed()
	if start, ok := g.starts[stamp]; ok {
		return now-start < generationLifetime
	}
	if !stamp.After(g.newest) {
		return false
	}
	g.newest = stamp
	g.starts[stamp] = now
	return true
}

func (s *Service) valid(entry model.RemoteChannel) bool {
	g := s.generations[entry.Channel.MorningID]
	if g == nil {
		return false
	}
	start, ok := g.starts[entry.OwnerTimestamp]
	return ok && s.config.Elapsed()-start < generationLifetime
}

// expire removes live stale declarations; disconnected caches remain display-only history.
func (s *Service) expire() time.Duration {
	s.mu.Lock()
	delay, changed := s.expireLocked()
	s.mu.Unlock()
	if changed {
		s.syncStatuses()
	}
	return delay
}

func (s *Service) expireLocked() (time.Duration, bool) {
	delay := generationLifetime
	changed := false
	now := s.config.Elapsed()
	for _, g := range s.generations {
		for stamp, start := range g.starts {
			remaining := generationLifetime - (now - start)
			if remaining <= 0 {
				delete(g.starts, stamp)
				changed = true
			} else {
				delay = min(delay, remaining)
			}
		}
	}
	for _, c := range s.connections() {
		if s.live(c) {
			c.advertised = slices.DeleteFunc(c.advertised, func(e model.RemoteChannel) bool { return !s.valid(e) })
		}
	}
	if changed {
		s.notifyAdvertisements()
	}
	return delay, changed
}

// watchState owns owner heartbeats and expiry; relayed changes never restamp foreign owners.
func (s *Service) watchState() {
	heartbeat := time.NewTicker(30 * time.Second)
	defer heartbeat.Stop()
	timer := time.NewTimer(generationLifetime)
	defer timer.Stop()
	for {
		var localChanges <-chan struct{}
		if channels := s.channelSource(); channels != nil {
			localChanges = channels.AdvertisementChanges()
		}
		keyChanges := s.keys.Changes()
		s.mu.Lock()
		remoteChanges := s.advertisementChanged
		delay, changed := s.expireLocked()
		s.mu.Unlock()
		if changed {
			s.syncStatuses()
		}
		timer.Reset(delay)
		refresh := false
		select {
		case <-s.ctx.Done():
			return
		case <-heartbeat.C:
			refresh = true
		case <-localChanges:
			refresh = true
		case <-keyChanges:
			refresh = true
		case <-remoteChanges:
		case <-timer.C:
		}
		if refresh {
			s.stampOwner(s.ctx)
		}
	}
}

// stampOwner starts a local owner generation strictly after every earlier one, including those issued before a restart:
// stamp = max(now, last + 1ms). Neighbours admit only newer stamps, so a wall clock stepping back must not reuse an older one.
// The stamp is persisted before neighbours can see it; a failed write keeps in-process order and is logged.
func (s *Service) stampOwner(ctx context.Context) {
	s.mu.Lock()
	stamp := s.config.Now().UTC()
	if !s.lastStamp.IsZero() {
		stamp = maxTime(stamp, s.lastStamp.Add(time.Millisecond))
	}
	s.lastStamp = stamp
	s.mu.Unlock()
	if err := s.store.SetSetting(ctx, model.SettingLinkOwnerTimestamp, stamp.Format(time.RFC3339Nano), ""); err != nil && ctx.Err() == nil {
		xlog.WithError(zerolog.Ctx(ctx).Error(), err).Msg("persist instance link owner timestamp failed")
	}
	s.mu.Lock()
	s.ownerTimestamp = stamp
	s.notifyAdvertisements()
	s.mu.Unlock()
}

// loadOwnerStamp restores the newest persisted owner generation; an unreadable value falls back to the wall clock.
func (s *Service) loadOwnerStamp(ctx context.Context) error {
	raw, err := s.store.SettingValue(ctx, model.SettingLinkOwnerTimestamp)
	if errors.Is(err, errors.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	last, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		zerolog.Ctx(ctx).Warn().Str("value", raw).Msg("ignore invalid instance link owner timestamp")
		return nil
	}
	s.mu.Lock()
	s.lastStamp = last.UTC()
	s.mu.Unlock()
	return nil
}

func maxTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return b
	}
	return a
}

// routeEntry chooses within the requested capability, newest first, then distance and connection order.
// Strictly enforces that the entry's owner matches the confirmed channels.morning_id.
func (s *Service) routeEntry(key routeKey) (*connection, model.RemoteChannel) {
	var source *connection
	var best model.RemoteChannel
	for _, c := range s.connections() {
		if !s.live(c) {
			continue
		}
		for _, e := range c.advertised {
			if e.Channel.ID != key.channel || !s.valid(e) || e.Permission&permissionRead == 0 {
				continue
			}
			if owner, ok := s.confirmedOwners[e.Channel.ID]; ok && owner != e.Channel.MorningID {
				continue
			}
			if key.tool != "" && (!e.Online || !slices.ContainsFunc(e.Tools, func(t model.ChannelTool) bool {
				return t.Name == key.tool && (t.ReadOnly || e.Permission&permissionWrite != 0)
			})) {
				continue
			}
			if source == nil || e.OwnerTimestamp.After(best.OwnerTimestamp) || e.OwnerTimestamp.Equal(best.OwnerTimestamp) && e.Degree < best.Degree {
				source, best = c, e
			}
		}
	}
	return source, best
}

func (s *Service) route(key routeKey) *connection {
	source, _ := s.routeEntry(key)
	return source
}
