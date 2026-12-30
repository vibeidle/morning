package channel

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"hash/fnv"
	"io"
	"time"

	"github.com/rs/zerolog"

	channelclient "github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

var syncRetryBackoffs = []time.Duration{
	time.Second,
	5 * time.Second,
	30 * time.Second,
	time.Minute,
	5 * time.Minute,
}

// RunConnected establishes a full sync baseline, then periodically reconciles it.
// Connection and recovery reuse source metadata; periodic sync refreshes it, and manual callers can request a refresh.
// Invalidations during cooldown coalesce into the next sync.
func (s *Service) RunConnected(ctx context.Context, info model.Channel) {
	s.wakeBackup(info.ID)
	wake := newSyncWake()
	s.syncMu.Lock()
	if ctx.Err() != nil {
		s.syncMu.Unlock()
		return
	}
	if s.wake == nil {
		s.wake = make(map[string]*syncWake)
	}
	s.wake[string(info.ID)] = wake
	s.syncMu.Unlock()
	defer func() {
		s.syncMu.Lock()
		if s.wake[string(info.ID)] == wake {
			delete(s.wake, string(info.ID))
		}
		s.syncMu.Unlock()
	}()
	attempt := 0
	refresh := false
	for ctx.Err() == nil {
		if !s.declares(info.ID, channelclient.ToolSyncPull) {
			select {
			case <-ctx.Done():
				return
			case <-wake.ch:
				s.takeWake(wake)
				continue
			}
		}
		s.takeWake(wake)
		_, err := s.Sync(ctx, string(info.ID), refresh)
		finished := time.Now()
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			xlog.WithError(zerolog.Ctx(ctx).Warn().Str("channel_id", string(info.ID)), err).Msg("sync failed; retry scheduled")
			wait := syncRetryBackoffs[min(attempt, len(syncRetryBackoffs)-1)]
			if attempt < len(syncRetryBackoffs)-1 {
				attempt++
			}
			timer := time.NewTimer(wait)
			waiting := true
			for waiting {
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
					refresh = false
					waiting = false
				case <-wake.ch:
					ev := s.takeWake(wake)
					if !ev.toolsChanged {
						continue
					}
					timer.Stop()
					attempt = 0
					refresh = false
					if !s.waitSyncCooldown(ctx, finished) {
						return
					}
					waiting = false
				}
			}
			continue
		}
		attempt = 0
		timer := time.NewTimer(time.Until(nextPeriodicSync(finished, string(info.ID))))
		waiting := true
		for waiting {
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
				refresh = true
				waiting = false
			case <-wake.ch:
				ev := s.takeWake(wake)
				if !ev.toolsChanged && (!ev.conflict || (!ev.conflictUnconditional && s.conflictCovered(ctx, info.ID, ev.conflictSeq))) {
					continue
				}
				timer.Stop()
				attempt = 0
				refresh = false
				if !s.waitSyncCooldown(ctx, finished) {
					return
				}
				waiting = false
			}
		}
	}
}

func (s *Service) conflictCovered(ctx context.Context, id base.ChannelID, conflictSeq int64) bool {
	if s.store == nil {
		return false
	}
	state, err := s.store.SyncState(ctx, id)
	if err != nil {
		return false
	}
	return state.LastAppliedSeq >= conflictSeq
}

func (s *Service) waitSyncCooldown(ctx context.Context, finished time.Time) bool {
	delay := s.toolConfig.SyncCooldown
	if delay <= 0 {
		delay = 30 * time.Second
	}
	remaining := delay - time.Since(finished)
	if remaining <= 0 {
		return ctx.Err() == nil
	}
	cooldown := time.NewTimer(remaining)
	defer cooldown.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-cooldown.C:
		return true
	}
}

// nextPeriodicSync spreads Channels' periodic full reconciliation across fixed one-hour slots.
func nextPeriodicSync(now time.Time, id string) time.Time {
	const interval = time.Hour
	h := fnv.New64a()
	_, _ = h.Write([]byte(id))
	next := now.Truncate(interval).Add(time.Duration(h.Sum64() % uint64(interval)))
	if !next.After(now) {
		next = next.Add(interval)
	}
	return next
}

// Sync reads a complete full sync, stages it, then commits atomically.
// At most two full syncs stage data at a time across Channels; callers can cancel while waiting for a slot.
// The execution deadline starts only after acquiring a concurrency slot.
func (s *Service) Sync(ctx context.Context, id string, refresh bool) (int, error) {
	if model.ToolCallerFrom(ctx).Kind == "" {
		ctx = model.WithToolCaller(ctx, "internal", "sync")
	}
	chID := base.ChannelID(id)
	s.setDirectorySyncQueued(chID)
	release, err := s.acquire(ctx, id, true)
	if err != nil {
		s.setDirectorySyncError(chID, err)
		return 0, err
	}
	defer release()
	select {
	case s.syncSlots <- struct{}{}:
		defer func() { <-s.syncSlots }()
	case <-ctx.Done():
		s.setDirectorySyncError(chID, ctx.Err())
		return 0, ctx.Err()
	}
	execTimeout := s.syncTimeout
	if execTimeout <= 0 {
		execTimeout = 3 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, execTimeout)
	defer cancel()
	resource, err := s.store.Channel(ctx, id)
	if err != nil {
		s.setDirectorySyncError(chID, err)
		return 0, err
	}
	if err := s.requireTool(resource.ID, channelclient.ToolSyncPull); err != nil {
		s.setDirectorySyncError(chID, err)
		return 0, err
	}
	client, err := s.GetClient(resource.ID)
	if err != nil {
		s.setDirectorySyncError(chID, err)
		return 0, err
	}
	s.setDirectorySyncStart(chID)
	var count int
	var contactsCount, groupsCount int
	prepared, err := s.store.PrepareSync(ctx, resource.ID, []string{"contacts", "groups", "members"}, func(add func(db.SyncChange) error) (int64, error) {
		result, err := client.Sync(ctx, refresh, func(record channelclient.SyncRecord) error {
			changes, err := changesForRecord(record, resource.ID)
			if err != nil {
				return sourceError(err)
			}
			for _, change := range changes {
				if err := add(change); err != nil {
					return err
				}
				s.addDirectorySyncReceived(chID, 1)
			}
			return nil
		})
		contactsCount = result.Contacts
		groupsCount = result.Groups
		count = result.Contacts + result.Groups + result.MemberRefs
		return result.Seq, err
	})
	if err != nil {
		s.setDirectorySyncError(chID, err)
		return 0, err
	}
	defer prepared.Close()
	err = s.ApplyCurrent(resource.ID, client, func() error { return prepared.Apply(ctx) })
	if err != nil {
		s.setDirectorySyncError(chID, err)
		return count, err
	}
	s.setDirectorySyncDone(chID)
	s.notifyDirectorySynced(chID)
	s.wakeBackup(chID)
	prunedContacts, prunedGroups := prepared.PrunedCounts()
	s.publishDirectoryUpdatedEvent(ctx, resource.ID, true, contactsCount+prunedContacts, groupsCount+prunedGroups)
	return count, nil
}

func (s *Service) publishDirectoryUpdatedEvent(ctx context.Context, channelID base.ChannelID, full bool, contacts, groups int) {
	if s.events == nil {
		return
	}
	data, err := json.Marshal(struct {
		Full     bool `json:"full"`
		Contacts int  `json:"contacts"`
		Groups   int  `json:"groups"`
	}{Full: full, Contacts: contacts, Groups: groups})
	if err != nil {
		return
	}
	if _, err := s.events.Publish(ctx, event.Event{
		ChannelID: string(channelID),
		Type:      event.DirectoryUpdated,
		Time:      time.Now(),
		Data:      jsontext.Value(data),
	}); err != nil && ctx.Err() == nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn().Str("channelID", string(channelID)), err).Msg("directory.updated publish failed")
	}
}

// changesForRecord converts source sync envelopes into internal changes with a trusted Channel ID.
func changesForRecord(record channelclient.SyncRecord, channelID base.ChannelID) ([]db.SyncChange, error) {
	if record.Contact != nil {
		value, err := ContactValue(*record.Contact, channelID)
		return []db.SyncChange{{Kind: "contacts", ID: value.ID, Contact: value}}, err
	}
	return groupChanges(*record.Group, channelID)
}

// groupChanges converts group metadata and whole-group member replacements, preserving the source's supported scope.
func groupChanges(v channelclient.GroupResp, channelID base.ChannelID) ([]db.SyncChange, error) {
	group, err := GroupValue(v, channelID)
	if err != nil {
		return nil, err
	}
	out := []db.SyncChange{{Kind: "groups", ID: v.ID, Group: group, CompleteMembers: true}}
	for _, member := range v.Members {
		value, err := GroupMemberValue(member, channelID, v.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, db.SyncChange{Kind: "members", ID: member.ContactID, GroupID: v.ID, Member: value})
	}
	return out, nil
}

var errSyncDuplicate = stderrors.New("sync delta already applied")

// applySyncDelta schedules recovery for invalid or conflicting deltas regardless of whether they came through HTTP.
func (s *Service) applySyncDelta(ctx context.Context, id string, delta model.SyncDelta) (err error) {
	defer func() {
		if err == nil {
			s.notifyDirectorySynced(base.ChannelID(id))
			s.wakeBackup(base.ChannelID(id))
		}
	}()
	defer func() {
		if errors.Is(err, base.ErrSyncInvalid) || errors.Is(err, errors.ErrConflict) {
			s.invalidateDeltaConflict(id, delta.Seq)
		}
	}()
	if delta.FullSyncRequired {
		if delta.Seq > 0 {
			state, err := s.store.SyncState(ctx, base.ChannelID(id))
			if err != nil {
				return err
			}
			if state.LastAppliedSeq >= delta.Seq {
				return nil
			}
		}
		return base.ErrSyncInvalid
	}
	if delta.Seq < 1 {
		return errors.ErrInvalidArgument.New("Sync sequence must be positive.")
	}
	release, err := s.acquire(ctx, id, false)
	if err != nil {
		return err
	}
	defer release()
	state, err := s.store.SyncState(ctx, base.ChannelID(id))
	if err != nil {
		return err
	}
	if state.LastAppliedSeq == 0 {
		return base.ErrSyncInvalid
	}
	if delta.Seq == state.LastAppliedSeq {
		return errSyncDuplicate
	}
	if delta.Seq < state.LastAppliedSeq || delta.Seq-state.LastAppliedSeq != 1 {
		return base.ErrSyncInvalid
	}
	channelID := base.ChannelID(id)
	var changes []db.SyncChange
	for _, v := range delta.Contacts {
		v.ChannelID = channelID
		changes = append(changes, db.SyncChange{Kind: "contacts", ID: v.ID, Contact: v})
	}
	groups := make(map[string]bool, len(delta.Groups))
	for _, v := range delta.Groups {
		v.ChannelID = channelID
		groups[v.ID] = true
		changes = append(changes, db.SyncChange{Kind: "groups", ID: v.ID, Group: v, CompleteMembers: true})
	}
	for _, v := range delta.Members {
		v.ChannelID = channelID
		if !groups[v.GroupID] {
			return errors.ErrInvalidArgument.New("Invalid group membership.")
		}
		changes = append(changes, db.SyncChange{Kind: "members", ID: v.ContactID, GroupID: v.GroupID, Member: v})
	}
	for _, id := range delta.RemovedContactIDs {
		changes = append(changes, db.SyncChange{Kind: "contacts", ID: id, Deleted: true})
	}
	for _, id := range delta.RemovedGroupIDs {
		changes = append(changes, db.SyncChange{Kind: "groups", ID: id, Deleted: true})
	}
	index := 0
	next := func() (db.SyncChange, error) {
		if index == len(changes) {
			return db.SyncChange{}, io.EOF
		}
		v := changes[index]
		index++
		return v, nil
	}
	contactsCount := len(delta.Contacts) + len(delta.RemovedContactIDs)
	groupsCount := len(delta.Groups) + len(delta.RemovedGroupIDs)
	err = s.ApplySession(ctx, func() error {
		return s.store.ApplySyncStream(ctx, base.ChannelID(id), db.SyncCommit{PreviousSeq: state.LastAppliedSeq, Seq: delta.Seq, Count: int64(len(changes)), Scopes: []string{"contacts", "groups", "members"}}, next)
	})
	if err == nil && contactsCount+groupsCount > 0 {
		s.publishDirectoryUpdatedEvent(ctx, channelID, false, contactsCount, groupsCount)
	}
	return err
}
