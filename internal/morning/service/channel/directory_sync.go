package channel

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json/v2"
	stderrors "errors"
	"io"
	"net/http"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

const (
	directoryProgressThrottleInterval = 250 * time.Millisecond
	directoryProgressThrottleCount    = 500
)

type directorySyncRuntime struct {
	status            string
	receivedCount     int64
	lastError         string
	lastBroadcastAt   time.Time
	lastBroadcastCnt  int64
	resyncPending     bool
	wantUnconditional bool
	wantOwner         base.MorningID
	wantEpoch         int64
	wantSeq           int64
}

// SetDirectorySyncedHook registers a callback invoked whenever a Channel commits a new L1 directory baseline or delta.
func (s *Service) SetDirectorySyncedHook(fn func(base.ChannelID)) {
	s.dirSyncMu.Lock()
	s.onDirectorySynced = fn
	s.dirSyncMu.Unlock()
}

func (s *Service) notifyDirectorySynced(id base.ChannelID) {
	s.dirSyncMu.Lock()
	fn := s.onDirectorySynced
	s.dirSyncMu.Unlock()
	if fn != nil {
		fn(id)
	}
}

// SetSyncTimeout overrides the post-slot execution timeout (used by tests to verify queuing semantics).
func (s *Service) SetSyncTimeout(d time.Duration) {
	if d > 0 {
		s.syncTimeout = d
	}
}

func (s *Service) setDirectorySyncQueued(id base.ChannelID) {
	s.dirSyncMu.Lock()
	if s.dirSync == nil {
		s.dirSync = make(map[base.ChannelID]*directorySyncRuntime)
	}
	rt := s.dirSync[id]
	if rt == nil {
		rt = &directorySyncRuntime{}
		s.dirSync[id] = rt
	}
	rt.status = model.DirectorySyncStatusQueued
	rt.receivedCount = 0
	rt.lastError = ""
	rt.lastBroadcastAt = time.Now()
	rt.lastBroadcastCnt = 0
	s.dirSyncMu.Unlock()
	s.publishDirectoryUpdated(id, model.DirectorySyncStatusQueued, 0, "")
}

func (s *Service) setDirectorySyncStart(id base.ChannelID) {
	s.dirSyncMu.Lock()
	if s.dirSync == nil {
		s.dirSync = make(map[base.ChannelID]*directorySyncRuntime)
	}
	rt := s.dirSync[id]
	if rt == nil {
		rt = &directorySyncRuntime{}
		s.dirSync[id] = rt
	}
	rt.status = model.DirectorySyncStatusSyncing
	rt.receivedCount = 0
	rt.lastError = ""
	rt.lastBroadcastAt = time.Now()
	rt.lastBroadcastCnt = 0
	s.dirSyncMu.Unlock()
	s.publishDirectoryUpdated(id, model.DirectorySyncStatusSyncing, 0, "")
}

func (s *Service) addDirectorySyncReceived(id base.ChannelID, delta int64) {
	s.dirSyncMu.Lock()
	rt := s.dirSync[id]
	if rt == nil {
		s.dirSyncMu.Unlock()
		return
	}
	rt.receivedCount += delta
	now := time.Now()
	shouldPublish := rt.receivedCount-rt.lastBroadcastCnt >= directoryProgressThrottleCount || now.Sub(rt.lastBroadcastAt) >= directoryProgressThrottleInterval
	count := rt.receivedCount
	if shouldPublish {
		rt.lastBroadcastAt = now
		rt.lastBroadcastCnt = count
	}
	s.dirSyncMu.Unlock()
	if shouldPublish {
		s.publishDirectoryUpdated(id, model.DirectorySyncStatusSyncing, count, "")
	}
}

func (s *Service) setDirectorySyncWaitingOwner(id base.ChannelID) {
	s.dirSyncMu.Lock()
	if s.dirSync == nil {
		s.dirSync = make(map[base.ChannelID]*directorySyncRuntime)
	}
	rt := s.dirSync[id]
	if rt == nil {
		rt = &directorySyncRuntime{}
		s.dirSync[id] = rt
	}
	rt.status = model.DirectorySyncStatusWaitingOwner
	rt.receivedCount = 0
	rt.lastError = ""
	s.dirSyncMu.Unlock()
	s.publishDirectoryUpdated(id, model.DirectorySyncStatusWaitingOwner, 0, "")
}

func (s *Service) setDirectorySyncDone(id base.ChannelID) {
	s.dirSyncMu.Lock()
	if s.dirSync == nil {
		s.dirSync = make(map[base.ChannelID]*directorySyncRuntime)
	}
	rt := s.dirSync[id]
	if rt == nil {
		rt = &directorySyncRuntime{}
		s.dirSync[id] = rt
	}
	rt.status = model.DirectorySyncStatusSynced
	rt.receivedCount = 0
	rt.lastError = ""
	s.dirSyncMu.Unlock()
	s.publishDirectoryUpdated(id, model.DirectorySyncStatusSynced, 0, "")
}

func (s *Service) setDirectorySyncError(id base.ChannelID, err error) {
	msg := ""
	if err != nil {
		msg = errors.Describe(err).Text()
	}
	s.dirSyncMu.Lock()
	if s.dirSync == nil {
		s.dirSync = make(map[base.ChannelID]*directorySyncRuntime)
	}
	rt := s.dirSync[id]
	if rt == nil {
		rt = &directorySyncRuntime{}
		s.dirSync[id] = rt
	}
	rt.status = model.DirectorySyncStatusError
	rt.receivedCount = 0
	rt.lastError = msg
	s.dirSyncMu.Unlock()
	s.publishDirectoryUpdated(id, model.DirectorySyncStatusError, 0, msg)
}

func (s *Service) clearDirectorySyncRuntime(id base.ChannelID) {
	s.dirSyncMu.Lock()
	delete(s.dirSync, id)
	s.dirSyncMu.Unlock()
	s.publishDirectoryUpdated(id, model.DirectorySyncStatusIdle, 0, "")
}

func (s *Service) publishDirectoryUpdated(id base.ChannelID, status string, received int64, errMsg string) {
	if s.events == nil {
		return
	}
	data, err := json.Marshal(struct {
		Status        string `json:"status"`
		ReceivedCount int64  `json:"receivedCount,omitempty"`
		Error         string `json:"error,omitempty"`
	}{Status: status, ReceivedCount: received, Error: errMsg})
	if err != nil {
		return
	}
	_, _ = s.events.Publish(context.Background(), event.Event{
		ChannelID: string(id),
		Type:      event.ChannelDirectoryUpdated,
		Time:      time.Now().UTC(),
		Data:      data,
	})
}

// ExportDirectory streams strictly L1 local directory tables (contacts, groups, group_members)
// and origin sync coordinates for id, never calling sync.pull or reading L2 tables.
func (s *Service) ExportDirectory(ctx context.Context, id base.ChannelID, emit func(model.DirectoryExportRecord) error) (model.DirectoryExportHeader, error) {
	if p := auth.FromContext(ctx); p != nil && !p.CanReadChannel(string(id)) {
		return model.DirectoryExportHeader{}, errors.ErrPermissionDenied
	}
	if _, _, err := s.remoteRow(ctx, id); err != nil {
		return model.DirectoryExportHeader{}, err
	}
	return s.store.ExportChannelDirectory(ctx, id, emit)
}

// SyncRemoteDirectory pulls a complete L1 snapshot over one pinned live link connection
// and commits it atomically with monotonic version protection.
func (s *Service) SyncRemoteDirectory(ctx context.Context, id base.ChannelID) error {
	return s.syncRemoteDirectory(ctx, id, true, "", 0, 0)
}

func (s *Service) syncRemoteDirectory(ctx context.Context, id base.ChannelID, force bool, wantOwner base.MorningID, wantEpoch, wantSeq int64) error {
	row, remote, err := s.remoteRow(ctx, id)
	if err != nil {
		return err
	}
	if !remote {
		_, err := s.Sync(ctx, string(id), true)
		return err
	}
	release, err := s.acquire(ctx, string(id), true)
	if err != nil {
		s.setDirectorySyncError(id, err)
		return err
	}
	defer release()
	row, remote, err = s.remoteRow(ctx, id)
	if err != nil || !remote {
		return err
	}
	if !force {
		state, sErr := s.store.SyncState(ctx, row.ID)
		if wantOwner != "" && wantSeq > 0 {
			if sErr == nil && watermarkSatisfied(state, wantOwner, wantEpoch, wantSeq) {
				return nil
			}
		} else if sErr == nil && state.LastAppliedSeq > 0 && state.OwnerMorningID == row.MorningID {
			return nil
		}
	}
	expectedPurgeGen := row.DirectoryPurgeGen
	s.setDirectorySyncQueued(id)
	select {
	case s.syncSlots <- struct{}{}:
		defer func() { <-s.syncSlots }()
	case <-ctx.Done():
		s.setDirectorySyncError(id, ctx.Err())
		return ctx.Err()
	}
	execTimeout := s.syncTimeout
	if execTimeout <= 0 {
		execTimeout = 3 * time.Minute
	}
	syncCtx, cancel := context.WithTimeout(ctx, execTimeout)
	defer cancel()

	remotes := s.remoteChannels()
	if remotes == nil {
		s.setDirectorySyncWaitingOwner(id)
		return model.ErrChannelOffline.Wrap(errors.ErrUnavailable, "Instance link service is unavailable.")
	}
	var ownerFromRoute base.MorningID
	var doPinned func(*http.Request) (*http.Response, error)
	if pinner, ok := remotes.(RemotePinnedRequester); ok {
		ownerFromRoute, doPinned, err = pinner.RemotePinnedSession(syncCtx, id)
		if err != nil {
			s.setDirectorySyncWaitingOwner(id)
			return err
		}
	} else {
		ownerFromRoute = row.MorningID
		doPinned = func(r *http.Request) (*http.Response, error) {
			return remotes.RemoteRequest(r.Context(), id, "", r)
		}
	}
	if ownerFromRoute != "" && ownerFromRoute != row.MorningID {
		conflictErr := errors.ErrConflict.New("Remote directory route owner does not match confirmed Channel owner.")
		s.setDirectorySyncError(id, conflictErr)
		return conflictErr
	}

	s.setDirectorySyncStart(id)
	req, err := http.NewRequestWithContext(syncCtx, http.MethodGet, "http://link"+remotePath(id, "directory-export"), nil)
	if err != nil {
		s.setDirectorySyncError(id, err)
		return err
	}
	resp, err := doPinned(req)
	if err != nil {
		if errors.Is(err, errors.ErrUnavailable) || errors.Is(err, model.ErrChannelOffline) {
			s.setDirectorySyncWaitingOwner(id)
		} else {
			s.setDirectorySyncError(id, err)
		}
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusServiceUnavailable {
		s.setDirectorySyncWaitingOwner(id)
		return model.ErrChannelOffline.Wrap(errors.ErrUnavailable, "Remote Channel owner directory is unavailable.")
	}
	if resp.StatusCode != http.StatusOK {
		statusErr := errors.ErrUpstream.Newf("Remote directory export failed with HTTP %d.", resp.StatusCode)
		s.setDirectorySyncError(id, statusErr)
		return statusErr
	}

	reader := bufio.NewReaderSize(resp.Body, 64*1024)
	firstLine, err := readNDJSONLine(reader)
	if err != nil {
		s.setDirectorySyncError(id, err)
		return errors.ErrUpstream.Wrap(err, "Incomplete remote directory export header.")
	}
	var header model.DirectoryExportHeader
	if err := json.Unmarshal(firstLine, &header); err != nil || header.Type != "header" {
		badErr := errors.ErrUpstream.New("Invalid remote directory export header.")
		s.setDirectorySyncError(id, badErr)
		return badErr
	}
	if !header.HasBaseline {
		s.setDirectorySyncWaitingOwner(id)
		return nil
	}
	if header.OwnerMorningID != row.MorningID || header.SyncEpoch < 1 || header.Seq < 1 {
		badErr := errors.ErrConflict.New("Remote directory export origin coordinates do not match confirmed Channel owner.")
		s.setDirectorySyncError(id, badErr)
		return badErr
	}

	prepared, err := s.store.PrepareSync(syncCtx, id, []string{"contacts", "groups", "members"}, func(add func(db.SyncChange) error) (int64, error) {
		var received int64
		for {
			line, readErr := readNDJSONLine(reader)
			if stderrors.Is(readErr, io.EOF) {
				return 0, errors.ErrUpstream.New("Remote directory export ended before completion trailer.")
			}
			if readErr != nil {
				return 0, errors.ErrUpstream.Wrap(readErr, "Remote directory export interrupted.")
			}
			var rec model.DirectoryExportRecord
			if err := json.Unmarshal(line, &rec); err != nil {
				return 0, errors.ErrUpstream.Wrap(err, "Malformed remote directory export record.")
			}
			switch rec.Type {
			case "contact":
				if rec.Contact == nil {
					return 0, errors.ErrUpstream.New("Missing contact payload in directory export.")
				}
				c, convErr := rec.Contact.ToContact(id)
				if convErr != nil {
					return 0, errors.ErrUpstream.Wrap(convErr, "Invalid contact payload in directory export.")
				}
				if err := add(db.SyncChange{Kind: "contacts", ID: c.ID, Contact: c}); err != nil {
					return 0, err
				}
				received++
				s.addDirectorySyncReceived(id, 1)
			case "group":
				if rec.Group == nil {
					return 0, errors.ErrUpstream.New("Missing group payload in directory export.")
				}
				g, convErr := rec.Group.ToGroup(id)
				if convErr != nil {
					return 0, errors.ErrUpstream.Wrap(convErr, "Invalid group payload in directory export.")
				}
				if err := add(db.SyncChange{Kind: "groups", ID: g.ID, Group: g, CompleteMembers: true}); err != nil {
					return 0, err
				}
				received++
				s.addDirectorySyncReceived(id, 1)
			case "member":
				if rec.Member == nil {
					return 0, errors.ErrUpstream.New("Missing member payload in directory export.")
				}
				m, convErr := rec.Member.ToGroupMember(id)
				if convErr != nil {
					return 0, errors.ErrUpstream.Wrap(convErr, "Invalid member payload in directory export.")
				}
				if err := add(db.SyncChange{Kind: "members", ID: m.ContactID, GroupID: m.GroupID, Member: m}); err != nil {
					return 0, err
				}
				received++
				s.addDirectorySyncReceived(id, 1)
			case "trailer":
				if !rec.Complete || rec.Count != received {
					return 0, errors.ErrUpstream.New("Remote directory export trailer mismatch.")
				}
				return header.Seq, nil
			default:
				return 0, errors.ErrUpstream.New("Unknown record type in remote directory export.")
			}
		}
	})
	if err != nil {
		s.setDirectorySyncError(id, err)
		return err
	}
	defer prepared.Close()
	prepared.SetRemoteOrigin(header.OwnerMorningID, header.SyncEpoch)
	prepared.SetExpectedPurgeGen(expectedPurgeGen)
	if err := prepared.Apply(syncCtx); err != nil {
		if errors.Is(err, model.ErrDirectoryStaleSnapshot) {
			s.setDirectorySyncDone(id)
			return nil
		}
		if errors.Is(err, model.ErrDirectorySyncAborted) {
			s.clearDirectorySyncRuntime(id)
			return err
		}
		s.setDirectorySyncError(id, err)
		return err
	}
	s.setDirectorySyncDone(id)
	s.notifyDirectorySynced(id)
	return nil
}

func readNDJSONLine(r *bufio.Reader) ([]byte, error) {
	line, err := r.ReadBytes('\n')
	if len(line) > 0 {
		for len(line) > 0 && (line[len(line)-1] == '\n' || line[len(line)-1] == '\r') {
			line = line[:len(line)-1]
		}
		if len(line) > 0 {
			return line, nil
		}
	}
	if err != nil {
		return nil, err
	}
	return readNDJSONLine(r)
}

// TriggerRemoteDirectorySync schedules a non-blocking remote L1 directory sync when needed.
// When force is false, already-synced or in-flight Channels are skipped; force=true re-reconciles (e.g. after ownership takeover).
func (s *Service) TriggerRemoteDirectorySync(id base.ChannelID, force bool) {
	s.triggerRemoteDirectorySync(id, force, "", 0, 0)
}

// TriggerRemoteDirectorySyncWatermark schedules a non-blocking remote L1 directory sync if local state is behind (owner, epoch, seq).
func (s *Service) TriggerRemoteDirectorySyncWatermark(id base.ChannelID, owner base.MorningID, epoch, seq int64) {
	s.triggerRemoteDirectorySync(id, false, owner, epoch, seq)
}

func watermarkSatisfied(st model.ChannelSyncState, owner base.MorningID, epoch, seq int64) bool {
	if owner == "" || seq <= 0 || st.OwnerMorningID != owner {
		return false
	}
	return st.SyncEpoch > epoch || (st.SyncEpoch == epoch && st.LastAppliedSeq >= seq)
}

func (s *Service) triggerRemoteDirectorySync(id base.ChannelID, force bool, wantOwner base.MorningID, wantEpoch, wantSeq int64) {
	s.mu.Lock()
	closed := s.closed
	bgCtx := s.toolContext
	s.mu.Unlock()
	if closed || bgCtx == nil || bgCtx.Err() != nil {
		return
	}
	s.dirSyncMu.Lock()
	if rt := s.dirSync[id]; rt != nil && (rt.status == model.DirectorySyncStatusQueued || rt.status == model.DirectorySyncStatusSyncing) {
		if force {
			rt.resyncPending = true
			rt.wantUnconditional = true
		} else if wantOwner != "" && wantSeq > 0 {
			rt.resyncPending = true
			if rt.wantOwner != wantOwner || wantEpoch > rt.wantEpoch || (wantEpoch == rt.wantEpoch && wantSeq > rt.wantSeq) {
				rt.wantOwner = wantOwner
				rt.wantEpoch = wantEpoch
				rt.wantSeq = wantSeq
			}
		}
		s.dirSyncMu.Unlock()
		return
	}
	s.dirSyncMu.Unlock()

	s.wg.Go(func() {
		ctx := auth.WithPrincipal(bgCtx, &auth.Principal{Kind: auth.LocalAdmin, Admin: true})
		runForce := force
		targetOwner, targetEpoch, targetSeq := wantOwner, wantEpoch, wantSeq
		for {
			row, remote, err := s.remoteRow(ctx, id)
			if err != nil || !remote {
				return
			}
			if !runForce {
				state, sErr := s.store.SyncState(ctx, row.ID)
				if targetOwner != "" && targetSeq > 0 {
					if sErr == nil && watermarkSatisfied(state, targetOwner, targetEpoch, targetSeq) {
						return
					}
				} else if sErr == nil && state.LastAppliedSeq > 0 && state.OwnerMorningID == row.MorningID {
					return
				}
			}
			if err := s.syncRemoteDirectory(ctx, id, runForce, targetOwner, targetEpoch, targetSeq); err != nil && !errors.Is(err, model.ErrChannelOffline) && !errors.Is(err, model.ErrDirectorySyncAborted) && bgCtx.Err() == nil {
				xlog.WithError(zerolog.Ctx(bgCtx).Warn().Str("channelID", string(id)), err).Msg("remote directory sync failed")
			}
			s.dirSyncMu.Lock()
			again := false
			nextForce := false
			var nextOwner base.MorningID
			var nextEpoch, nextSeq int64
			if rt := s.dirSync[id]; rt != nil && rt.resyncPending {
				again = true
				nextForce = rt.wantUnconditional
				nextOwner, nextEpoch, nextSeq = rt.wantOwner, rt.wantEpoch, rt.wantSeq
				rt.resyncPending = false
				rt.wantUnconditional = false
				rt.wantOwner = ""
				rt.wantEpoch = 0
				rt.wantSeq = 0
			}
			s.dirSyncMu.Unlock()
			if !again || bgCtx.Err() != nil {
				return
			}
			runForce = nextForce
			targetOwner, targetEpoch, targetSeq = nextOwner, nextEpoch, nextSeq
		}
	})
}

// SyncDirectory triggers an idempotent directory synchronization for a local or remote Channel
// and returns the current ChannelDirectoryState.
func (s *Service) SyncDirectory(ctx context.Context, id base.ChannelID, refresh bool) (model.ChannelDirectoryState, error) {
	row, remote, err := s.remoteRow(ctx, id)
	if err != nil {
		return model.ChannelDirectoryState{}, err
	}
	if remote {
		if err := s.SyncRemoteDirectory(ctx, row.ID); err != nil && !errors.Is(err, model.ErrChannelOffline) {
			return s.DirectoryState(ctx, row.ID)
		}
		return s.DirectoryState(ctx, row.ID)
	}
	if _, err := s.Sync(ctx, string(row.ID), refresh); err != nil {
		return model.ChannelDirectoryState{}, err
	}
	return s.DirectoryState(ctx, row.ID)
}

// PurgeRemoteDirectoryCache clears the local L1 directory cache for a disabled remote Channel
// and records a channel_disabled tombstone.
func (s *Service) PurgeRemoteDirectoryCache(ctx context.Context, id base.ChannelID) error {
	if err := s.store.PurgeDisabledRemoteChannelDirectory(ctx, id); err != nil {
		return err
	}
	s.clearDirectorySyncRuntime(id)
	return nil
}

// DirectoryState returns the current live + persisted L1 directory synchronization summary for one Channel.
func (s *Service) DirectoryState(ctx context.Context, id base.ChannelID) (model.ChannelDirectoryState, error) {
	ch, err := s.store.Channel(ctx, string(id))
	if err != nil {
		return model.ChannelDirectoryState{}, err
	}
	states, err := s.BatchDirectoryStates(ctx, []model.Channel{ch})
	if err != nil {
		return model.ChannelDirectoryState{}, err
	}
	return states[ch.ID], nil
}

// BatchDirectoryStates computes live + persisted L1 directory synchronization summaries for a batch of Channels.
func (s *Service) BatchDirectoryStates(ctx context.Context, channels []model.Channel) (map[base.ChannelID]model.ChannelDirectoryState, error) {
	out := make(map[base.ChannelID]model.ChannelDirectoryState, len(channels))
	if len(channels) == 0 {
		return out, nil
	}
	local, err := s.store.Morning(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]base.ChannelID, 0, len(channels))
	for _, ch := range channels {
		ids = append(ids, ch.ID)
	}
	countsByID, err := s.store.BatchChannelDirectoryCounts(ctx, ids)
	if err != nil {
		return nil, err
	}
	syncByID, err := s.store.AllChannelSyncStates(ctx)
	if err != nil {
		return nil, err
	}
	enablements, err := s.store.AllChannelEnablements(ctx)
	if err != nil {
		return nil, err
	}
	s.dirSyncMu.Lock()
	runtimeCopy := make(map[base.ChannelID]directorySyncRuntime, len(ids))
	for _, id := range ids {
		if rt := s.dirSync[id]; rt != nil {
			runtimeCopy[id] = *rt
		}
	}
	s.dirSyncMu.Unlock()

	for _, ch := range channels {
		st := syncByID[ch.ID]
		cnt := countsByID[ch.ID]
		rt, hasRT := runtimeCopy[ch.ID]
		isRemote := ch.MorningID != local.ID
		hasSynced := st.LastAppliedSeq > 0 || cnt.Contacts > 0 || cnt.Groups > 0 || cnt.Members > 0

		status := model.DirectorySyncStatusIdle
		var received int64
		var errMsg string
		if isRemote && enablements[ch.ID] != model.ChannelEnablementEnabled {
			if hasSynced {
				status = model.DirectorySyncStatusSynced
			}
		} else if hasRT && (rt.status == model.DirectorySyncStatusQueued || rt.status == model.DirectorySyncStatusSyncing || rt.status == model.DirectorySyncStatusError || rt.status == model.DirectorySyncStatusWaitingOwner) {
			status = rt.status
			received = rt.receivedCount
			errMsg = rt.lastError
		} else if hasSynced {
			status = model.DirectorySyncStatusSynced
		} else if isRemote && enablements[ch.ID] == model.ChannelEnablementEnabled && !s.IsOnline(ch.ID) {
			status = model.DirectorySyncStatusWaitingOwner
		}

		var lastSyncedAt *time.Time
		if !st.SyncedAt.IsZero() {
			t := st.SyncedAt.UTC()
			lastSyncedAt = &t
		}
		out[ch.ID] = model.ChannelDirectoryState{
			Status:         status,
			ReceivedCount:  received,
			ContactsCount:  cnt.Contacts,
			GroupsCount:    cnt.Groups,
			MembersCount:   cnt.Members,
			LastSyncedAt:   lastSyncedAt,
			Error:          errMsg,
			OwnerMorningID: cmp.Or(st.OwnerMorningID, ch.MorningID),
			SyncEpoch:      st.SyncEpoch,
			Seq:            st.LastAppliedSeq,
		}
	}
	return out, nil
}

// HasLocalDirectory reports whether channelID is authorized/enabled and has locally cached L1 directory rows.
func (s *Service) HasLocalDirectory(ctx context.Context, channelID base.ChannelID) (bool, error) {
	if _, _, err := s.remoteRow(ctx, channelID); err != nil {
		return false, err
	}
	return s.store.HasChannelDirectory(ctx, channelID)
}

// LocalContactsByIDs batch-reads locally cached contacts for an authorized/enabled Channel without remote RPC.
func (s *Service) LocalContactsByIDs(ctx context.Context, channelID base.ChannelID, ids []string) ([]model.Contact, error) {
	if _, _, err := s.remoteRow(ctx, channelID); err != nil {
		return nil, err
	}
	return s.store.ContactsByIDs(ctx, channelID, ids)
}

// LocalGroup reads one locally cached group for an authorized/enabled Channel without remote RPC.
func (s *Service) LocalGroup(ctx context.Context, channelID base.ChannelID, groupID string) (model.Group, error) {
	if _, _, err := s.remoteRow(ctx, channelID); err != nil {
		return model.Group{}, err
	}
	return s.store.LocalGroup(ctx, channelID, groupID)
}

// LocalContact reads one locally cached contact for an authorized/enabled Channel without remote RPC.
func (s *Service) LocalContact(ctx context.Context, channelID base.ChannelID, contactID string) (model.Contact, error) {
	if _, _, err := s.remoteRow(ctx, channelID); err != nil {
		return model.Contact{}, err
	}
	return s.store.LocalContact(ctx, channelID, contactID)
}
