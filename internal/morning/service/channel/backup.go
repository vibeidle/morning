package channel

import (
	"context"
	"encoding/json/v2"
	stderrors "errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

// BackupFiles provides reads for backing up global attachments without changing global File ownership.
type BackupFiles interface {
	Open(context.Context, string, base.ChannelID) (*http.Response, error)
}

type backupEntry struct {
	channelID base.ChannelID
	// pageMu serializes only invalidation acceptance and page commits; it is not held while reading the source.
	pageMu      sync.Mutex
	pageSession string
	// pageTouched retains message identities only for the current in-flight page and releases them as soon as the page finishes.
	pageTouched map[string]bool
	// pageSeen retains committed continuation cursors to reject A-to-B-to-A cycles across backup rounds.
	pageSeen map[string]map[string]bool
	// overflow, guarded by pageMu, holds message events admitted while the queue was full, at most one per message.
	// An event stays held until its replayed save has finished, so later events for its message keep joining it.
	overflow []backupEvent
	// held numbers overflow writes so a replay can tell whether its event was replaced while it was being saved.
	held        uint64
	operation   sync.Mutex
	state       sync.Mutex
	mu          sync.RWMutex
	handle      *database.Handle
	migrated    bool
	indexProbed bool
	indexState  db.BackupIndexState
	dir         string
	enabled     bool
	status      string
	lastError   string
	cancel      context.CancelFunc
	done        chan struct{}
	wake        chan struct{}
}

type backupEvent struct {
	channelID  base.ChannelID
	kind       string
	message    model.Message
	subsession model.Subsession
	held       uint64
}

type backupManager struct {
	owner   *Service
	home    string
	files   BackupFiles
	ctx     context.Context
	cancel  context.CancelFunc
	mu      sync.Mutex
	entries map[base.ChannelID]*backupEntry
	closed  bool
	readers sync.WaitGroup
	events  chan backupEvent
	// overflowed wakes the reader to replay entries' overflow once the queue drains.
	overflowed chan struct{}
	slots      chan struct{}
	// beforeReplay, set only by tests before events flow, runs on the queue reader just before a held event is saved.
	beforeReplay func(backupEvent)
}

// StartBackups initializes the backup lifecycle before accepting connections; data is opened only on demand.
func (s *Service) StartBackups(ctx context.Context, home string, files BackupFiles) error {
	ctx, cancel := context.WithCancel(ctx)
	b := &backupManager{owner: s, home: filepath.Join(home, "backup"), files: files, ctx: ctx, cancel: cancel, entries: make(map[base.ChannelID]*backupEntry), slots: make(chan struct{}, 2), events: make(chan backupEvent, 512), overflowed: make(chan struct{}, 1)}
	s.backups = b
	if entries, err := os.ReadDir(b.home); err == nil {
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			chID := base.ChannelID(entry.Name())
			if chID.Validate() != nil {
				continue
			}
			if _, statErr := os.Stat(filepath.Join(b.home, entry.Name(), "db", "backup.db")); statErr == nil {
				s.sessionTargets.SetBackupEnabled(chID, true)
			}
		}
	}
	rows, err := s.store.BackupChannels(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if _, err := s.UpdateMessageBackup(ctx, row.ID, true); err != nil {
			return err
		}
	}
	b.readers.Go(func() {
		for {
			select {
			case <-ctx.Done():
				return
			case item := <-b.events:
				b.save(ctx, item)
			case <-b.overflowed:
			}
			if len(b.events) == 0 {
				b.replayOverflow(ctx)
			}
		}
	})
	return nil
}

// decodeBackupEvent validates and converts backup events once so admission and asynchronous storage apply identical rules.
func decodeBackupEvent(id base.ChannelID, selfID, kind string, data []byte) (backupEvent, error) {
	item := backupEvent{channelID: id, kind: kind}
	switch kind {
	case event.SubsessionUpdated:
		var thread channelclient.SubsessionResp
		if err := json.Unmarshal(data, &thread); err != nil {
			return backupEvent{}, err
		}
		if !base.ValidKey(thread.ID) || !base.ValidKey(thread.SessionID) || !base.ValidKey(thread.AnchorMessageID) {
			return backupEvent{}, errors.ErrInvalidArgument
		}
		row, err := SubsessionValue(thread, id)
		if err != nil {
			return backupEvent{}, err
		}
		item.subsession = row
	case "message.removed":
		var ref channelclient.MessageRemoved
		if err := json.Unmarshal(data, &ref); err != nil {
			return backupEvent{}, err
		}
		if !base.ValidKey(ref.SessionID) || !base.ValidKey(ref.ID) {
			return backupEvent{}, errors.ErrInvalidArgument
		}
		item.message = model.Message{ChannelID: id, SessionID: ref.SessionID, ID: ref.ID}
	case "message.created", "message.updated":
		var raw channelclient.MessageResp
		if err := json.Unmarshal(data, &raw); err != nil {
			return backupEvent{}, err
		}
		row, err := MessageValue(raw, id, selfID)
		if err != nil {
			return backupEvent{}, err
		}
		item.message = row
	default:
		return backupEvent{}, errors.ErrInvalidArgument
	}
	return item, nil
}

// enqueue queues in acceptance order under the source commit lock; backup failures do not block other event consumers.
func (b *backupManager) enqueue(ev event.Event, selfID string) event.PublishResult {
	if ev.Type != "message.created" && ev.Type != "message.updated" && ev.Type != "message.removed" && ev.Type != event.SubsessionUpdated || b.ctx.Err() != nil {
		return event.NoSubscribers
	}
	item, err := decodeBackupEvent(base.ChannelID(ev.ChannelID), selfID, ev.Type, ev.Data)
	if err != nil {
		zerolog.Ctx(b.ctx).Warn().Str("channelID", ev.ChannelID).Msg("Invalid message backup event")
		return event.NoSubscribers
	}
	return b.enqueueDecoded(item)
}

func (b *backupManager) enqueueDecoded(item backupEvent) event.PublishResult {
	if b == nil || b.ctx.Err() != nil {
		return event.NoSubscribers
	}
	e, err := b.entry(item.channelID)
	if err != nil {
		return event.NoSubscribers
	}
	e.pageMu.Lock()
	defer e.pageMu.Unlock()
	accepted := e.stash(item, false)
	if !accepted {
		select {
		case b.events <- item:
			accepted = true
		default:
			accepted = e.stash(item, true)
		}
	}
	if !accepted {
		zerolog.Ctx(b.ctx).Warn().Str("channelID", string(item.channelID)).Msg("Message backup event capacity is busy; event dropped")
		return event.Dropped
	}
	if item.kind != event.SubsessionUpdated && e.pageSession == item.message.SessionID {
		e.pageTouched[item.message.ID] = true
	}
	if len(e.overflow) > 0 {
		select {
		case b.overflowed <- struct{}{}:
		default:
		}
	}
	return event.Accepted
}

// stash runs under pageMu. Once a message has overflow, its later events join it so they cannot overtake it; with full set,
// edits and recalls also start overflow, while creations are left to the source pages. A recall is final for its message.
func (e *backupEntry) stash(item backupEvent, full bool) bool {
	if item.kind == event.SubsessionUpdated {
		return false
	}
	for i, held := range e.overflow {
		if held.message.SessionID == item.message.SessionID && held.message.ID == item.message.ID {
			if held.kind != "message.removed" {
				e.held++
				item.held = e.held
				e.overflow[i] = item
			}
			return true
		}
	}
	if !full || item.kind == "message.created" {
		return false
	}
	e.held++
	item.held = e.held
	e.overflow = append(e.overflow, item)
	return true
}

// replayOverflow runs on the queue reader once the queue is empty, so every event queued before an overflowed one is already saved.
// Each entry saves its oldest held event and releases it only afterwards, unless a newer event replaced it meanwhile; stash only
// replaces in place or appends, so the oldest event stays first.
func (b *backupManager) replayOverflow(ctx context.Context) {
	b.mu.Lock()
	entries := make([]*backupEntry, 0, len(b.entries))
	for _, e := range b.entries {
		entries = append(entries, e)
	}
	b.mu.Unlock()
	for _, e := range entries {
		for ctx.Err() == nil {
			e.pageMu.Lock()
			if len(e.overflow) == 0 {
				e.pageMu.Unlock()
				break
			}
			item := e.overflow[0]
			e.pageMu.Unlock()
			if b.beforeReplay != nil {
				b.beforeReplay(item)
			}
			b.save(ctx, item)
			e.pageMu.Lock()
			if len(e.overflow) > 0 && e.overflow[0].held == item.held {
				e.overflow = slices.Delete(e.overflow, 0, 1)
			}
			e.pageMu.Unlock()
		}
	}
}

func (b *backupManager) save(ctx context.Context, item backupEvent) {
	if err := b.message(ctx, item); err != nil && ctx.Err() == nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn().Str("channelID", string(item.channelID)), err).Msg("Message backup event failed")
	}
}

// entry locates the handle under the index lock without holding it while waiting for any Channel's I/O.
func (b *backupManager) entry(id base.ChannelID) (*backupEntry, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed || b.ctx.Err() != nil {
		return nil, errors.ErrUnavailable
	}
	e := b.entries[id]
	if e == nil {
		e = &backupEntry{channelID: id, dir: filepath.Join(b.home, string(id)), status: "disabled", wake: make(chan struct{}, 1)}
		b.entries[id] = e
	}
	return e, nil
}

func (b *backupManager) openReadOnlyNoDDL(ctx context.Context, e *backupEntry, id base.ChannelID) error {
	if b.ctx.Err() != nil {
		return errors.ErrUnavailable
	}
	if e.handle != nil {
		if !e.indexProbed {
			st, err := db.ProbeBackupIndexes(ctx, e.handle)
			if err != nil {
				return err
			}
			e.indexState = st
			e.indexProbed = true
		}
		return nil
	}
	dir := filepath.Join(b.home, string(id))
	path := filepath.Join(dir, "db", "backup.db")
	if _, err := os.Stat(path); err != nil {
		if stderrors.Is(err, os.ErrNotExist) {
			return errors.ErrNotFound
		}
		return err
	}
	cfg := database.DefaultConfig(database.SQLite)
	cfg.SQLite.Path = path
	cfg.SQLite.Reader = database.PoolConfig{MaxOpen: 2, MaxIdle: 1}
	h, err := database.Open(ctx, cfg, *zerolog.Ctx(b.ctx))
	if err != nil {
		return err
	}
	st, err := db.ProbeBackupIndexes(ctx, h)
	if err != nil {
		_ = h.Close()
		return err
	}
	e.handle = h
	e.migrated = false
	e.indexState = st
	e.indexProbed = true
	return nil
}

func (b *backupManager) ensureWritableMigrated(ctx context.Context, e *backupEntry, id base.ChannelID, create bool) error {
	if b.ctx.Err() != nil {
		return errors.ErrUnavailable
	}
	if e.handle == nil {
		dir := filepath.Join(b.home, string(id))
		path := filepath.Join(dir, "db", "backup.db")
		if !create {
			if _, err := os.Stat(path); err != nil {
				if stderrors.Is(err, os.ErrNotExist) {
					return errors.ErrNotFound
				}
				return err
			}
		}
		if create {
			for _, part := range []string{"db", "files"} {
				if err := os.MkdirAll(filepath.Join(dir, part), 0755); err != nil {
					return err
				}
			}
		}
		cfg := database.DefaultConfig(database.SQLite)
		cfg.SQLite.Path = path
		cfg.SQLite.Reader = database.PoolConfig{MaxOpen: 2, MaxIdle: 1}
		h, err := database.Open(ctx, cfg, *zerolog.Ctx(b.ctx))
		if err != nil {
			return err
		}
		if err = db.InitBackup(ctx, h); err != nil {
			_ = h.Close()
			return err
		}
		st, err := db.ProbeBackupIndexes(ctx, h)
		if err != nil {
			_ = h.Close()
			return err
		}
		e.handle = h
		e.migrated = true
		e.indexState = st
		e.indexProbed = true
		return nil
	}
	if !e.migrated {
		if err := db.InitBackup(ctx, e.handle); err != nil {
			return err
		}
		st, err := db.ProbeBackupIndexes(ctx, e.handle)
		if err != nil {
			return err
		}
		e.migrated = true
		e.indexState = st
		e.indexProbed = true
	}
	return nil
}

// open prepares a writable backup handle within entry.operation; reading a missing backup does not create files.
func (b *backupManager) open(ctx context.Context, e *backupEntry, id base.ChannelID, create bool) error {
	return b.ensureWritableMigrated(ctx, e, id, create)
}

// read holds a shared read-only lease without running DDL; directory cleanup waits for lease release.
func (b *backupManager) read(ctx context.Context, id base.ChannelID) (*backupEntry, func(), error) {
	e, err := b.entry(id)
	if err != nil {
		return nil, nil, err
	}
	e.operation.Lock()
	defer e.operation.Unlock()
	if err = b.openReadOnlyNoDDL(ctx, e, id); err != nil {
		return nil, nil, err
	}
	e.mu.RLock()
	return e, e.mu.RUnlock, nil
}

// readSnapshot acquires a shared read-only lease and captures an immutable handle and index-state snapshot under operation.
func (b *backupManager) readSnapshot(ctx context.Context, id base.ChannelID) (*database.Handle, db.BackupIndexState, func(), error) {
	e, err := b.entry(id)
	if err != nil {
		return nil, db.BackupIndexState{}, nil, err
	}
	e.operation.Lock()
	defer e.operation.Unlock()
	if err = b.openReadOnlyNoDDL(ctx, e, id); err != nil {
		return nil, db.BackupIndexState{}, nil, err
	}
	e.mu.RLock()
	return e.handle, e.indexState, e.mu.RUnlock, nil
}

// writeLease ensures the backup handle is opened and migrated before granting a write lease.
func (b *backupManager) writeLease(ctx context.Context, id base.ChannelID, create bool) (*backupEntry, func(), error) {
	e, err := b.entry(id)
	if err != nil {
		return nil, nil, err
	}
	e.operation.Lock()
	defer e.operation.Unlock()
	if err = b.ensureWritableMigrated(ctx, e, id, create); err != nil {
		return nil, nil, err
	}
	e.mu.RLock()
	return e, e.mu.RUnlock, nil
}

// UpdateMessageBackup updates the sole switch; pausing retains existing content, and re-enabling first fills recent gaps.
func (s *Service) UpdateMessageBackup(ctx context.Context, id base.ChannelID, enabled bool) (model.Channel, error) {
	if _, remote, err := s.remoteRow(ctx, id); err != nil {
		return model.Channel{}, err
	} else if remote {
		return model.Channel{}, errors.ErrPermissionDenied.New("Remote Channels cannot be backed up.")
	}
	row, err := s.store.Channel(ctx, string(id))
	if err != nil {
		return row, err
	}

	b := s.backups
	if b == nil {
		return row, errors.ErrUnavailable
	}
	e, err := b.entry(id)
	if err != nil {
		return row, err
	}
	e.operation.Lock()
	defer e.operation.Unlock()
	if b.ctx.Err() != nil {
		return row, errors.ErrUnavailable
	}
	if enabled {
		if err = b.open(ctx, e, id, true); err != nil {
			return row, err
		}
		if e.cancel == nil {
			if err = s.store.CopyBackupDirectory(ctx, e.handle, row); err != nil {
				return row, err
			}
		}
	}
	if err = s.store.SetMessageBackup(ctx, id, enabled); err != nil {
		return row, err
	}
	row.MessageBackupEnabled = enabled
	if enabled {
		s.sessionTargets.SetBackupEnabled(id, true)
		if e.cancel == nil {
			runctx, cancel := context.WithCancel(b.ctx)
			e.state.Lock()
			e.enabled = true
			e.status = "waiting"
			e.lastError = ""
			e.state.Unlock()
			e.cancel = cancel
			e.done = make(chan struct{})
			go b.work(runctx, id, e)
		}
		select {
		case e.wake <- struct{}{}:
		default:
		}
	} else {
		b.stopEntry(e)
		s.sessionTargets.InvalidateChannel(id)
	}
	return row, nil
}

// stopEntry is called within entry.operation; the worker does not acquire that lock.
func (b *backupManager) stopEntry(e *backupEntry) {
	if e.cancel != nil {
		e.cancel()
		<-e.done
		e.cancel = nil
	}
	e.state.Lock()
	e.enabled = false
	e.status = "disabled"
	e.state.Unlock()
}

// DeleteMessageBackup disables backup, waits for handles to be released, and deletes the directory; failure leaves backup disabled.
func (s *Service) DeleteMessageBackup(ctx context.Context, id base.ChannelID) error {
	_, err := s.store.Channel(ctx, string(id))
	if err != nil {
		return err
	}

	b := s.backups
	if b == nil {
		return errors.ErrUnavailable
	}
	e, err := b.entry(id)
	if err != nil {
		return err
	}
	e.operation.Lock()
	defer e.operation.Unlock()
	if b.ctx.Err() != nil {
		return errors.ErrUnavailable
	}
	if err = s.store.SetMessageBackup(ctx, id, false); err != nil {
		return err
	}
	b.stopEntry(e)
	s.sessionTargets.SetBackupEnabled(id, false)
	s.sessionTargets.InvalidateChannel(id)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.handle != nil {
		err = e.handle.Close()
		e.handle = nil
		e.migrated = false
		e.indexProbed = false
		e.indexState = db.BackupIndexState{}
		if err != nil {
			return err
		}
	}

	return os.RemoveAll(filepath.Join(b.home, string(id)))
}

// detachMessageBackup stops any active backup worker and closes open handles for id without removing files on disk.
func (s *Service) detachMessageBackup(id base.ChannelID) {
	b := s.backups
	if b == nil {
		return
	}
	b.mu.Lock()
	e := b.entries[id]
	if e != nil {
		delete(b.entries, id)
	}
	b.mu.Unlock()
	if e == nil {
		return
	}
	e.operation.Lock()
	defer e.operation.Unlock()
	b.stopEntry(e)
	s.sessionTargets.SetBackupEnabled(id, false)
	s.sessionTargets.InvalidateChannel(id)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.handle != nil {
		_ = e.handle.Close()
		e.handle = nil
		e.migrated = false
		e.indexProbed = false
		e.indexState = db.BackupIndexState{}
	}
}

// backupFootprint reports whether local backup files exist on disk for id and their total byte size.
func (s *Service) backupFootprint(id base.ChannelID) (bool, *int64) {
	b := s.backups
	if b == nil || b.home == "" {
		return false, nil
	}
	dir := filepath.Join(b.home, string(id))
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return false, nil
	}
	var total int64
	hasFile := false
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return nil
		}
		hasFile = true
		if fi, statErr := d.Info(); statErr == nil {
			total += fi.Size()
		}
		return nil
	})
	if !hasFile {
		return false, nil
	}
	return true, &total
}

// MessageBackupProgress returns a read-only summary, with zero progress when no backup directory exists.
// A ready status must include the media counters from the completed sweep.
func (s *Service) MessageBackupProgress(ctx context.Context, id base.ChannelID) (model.MessageBackup, error) {
	row, err := s.store.Channel(ctx, string(id))
	if err != nil {
		return model.MessageBackup{}, err
	}
	result := model.MessageBackup{Status: "disabled"}
	if row.MessageBackupEnabled {
		result.Status = "waiting"
	}
	if s.backups == nil {
		return result, nil
	}
	e, release, err := s.backups.read(ctx, id)
	if errors.Is(err, errors.ErrNotFound) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	defer release()
	e.state.Lock()
	status, lastError := e.status, e.lastError
	e.state.Unlock()
	result, err = db.BackupSummary(ctx, e.handle)
	result.Status, result.Error = status, lastError
	if !row.MessageBackupEnabled {
		result.Status = "disabled"
	} else if !s.IsOnline(id) {
		result.Status = "waiting"
	}
	return result, err
}

func (s *Service) wakeBackup(id base.ChannelID) {
	b := s.backups
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if e := b.entries[id]; e != nil && !b.closed {
		select {
		case e.wake <- struct{}{}:
		default:
		}
	}
}

func (b *backupManager) close() error {
	b.cancel()
	b.readers.Wait()
	b.mu.Lock()
	b.closed = true
	entries := make([]*backupEntry, 0, len(b.entries))
	for _, e := range b.entries {
		entries = append(entries, e)
	}
	b.mu.Unlock()
	var result error
	for _, e := range entries {
		e.operation.Lock()
		b.stopEntry(e)
		e.mu.Lock()
		if e.handle != nil {
			result = stderrors.Join(result, e.handle.Close())
			e.handle = nil
			e.migrated = false
			e.indexProbed = false
			e.indexState = db.BackupIndexState{}
		}
		e.mu.Unlock()
		e.operation.Unlock()
	}
	return result
}

func (b *backupManager) message(ctx context.Context, item backupEvent) error {
	info, err := b.owner.store.Channel(ctx, string(item.channelID))
	if err != nil {
		return err
	}
	removed := item.kind == "message.removed"
	if !info.MessageBackupEnabled && !removed {
		return nil
	}
	e, release, err := b.writeLease(ctx, item.channelID, false)
	if errors.Is(err, errors.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	defer release()
	e.state.Lock()
	enabled := e.enabled
	e.state.Unlock()
	if !enabled && !removed {
		return nil
	}
	if item.kind == event.SubsessionUpdated {
		return db.SaveBackupSubsession(ctx, e.handle, item.subsession)
	}
	return db.SaveBackupEvent(ctx, e.handle, item.message, removed)
}
