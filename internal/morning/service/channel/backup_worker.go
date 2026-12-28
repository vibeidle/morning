package channel

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	stderrors "errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func (b *backupManager) work(ctx context.Context, id base.ChannelID, e *backupEntry) {
	defer close(e.done)
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	failed := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-e.wake:
		case <-ticker.C:
			if failed {
				continue
			}
		}
		if !b.owner.IsOnline(id) {
			continue
		}
		e.state.Lock()
		e.status = "syncing"
		e.lastError = ""
		e.state.Unlock()
		err := b.sync(ctx, id, e)
		if ctx.Err() != nil {
			return
		}
		failed = err != nil
		e.state.Lock()
		if err != nil {
			e.status = "error"
			e.lastError = errors.Describe(err).Message
		} else {
			e.status = "ready"
		}
		e.state.Unlock()
	}
}

// callSlot bounds background source traffic without holding a slot between pages.
func (b *backupManager) callSlot(ctx context.Context, fn func() error) error {
	select {
	case b.slots <- struct{}{}:
		defer func() { <-b.slots }()
		return fn()
	case <-ctx.Done():
		return ctx.Err()
	}
}

// sync discovers every session, reusing source cursors only for identical queries. Each sweep takes at most one
// recent and one historical page per session so a large backlog cannot starve the other sessions.
func (b *backupManager) sync(ctx context.Context, id base.ChannelID, e *backupEntry) error {
	ctx = model.WithToolCaller(ctx, "internal", "backup")
	client, err := b.owner.GetClient(id)
	if err != nil {
		return err
	}
	info, err := b.owner.store.Channel(ctx, string(id))
	if err != nil {
		return err
	}
	if err = b.owner.store.CopyBackupDirectory(ctx, e.handle, info); err != nil {
		return err
	}
	now := sqltype.NormalizeTime(time.Now())
	seenSessions := make(map[string]bool)
	var sessionActivities []model.IdentityActivity
	for cursor := ""; ; {
		obsEpoch, obsSeq := b.owner.sessionTargets.BeginObservation(id)
		var page channelclient.SessionPage
		if err = b.callSlot(ctx, func() error {
			var callErr error
			page, callErr = client.ListSessions(withSkipToolLog(ctx), cursor, "", channelclient.SessionFilter{}, 100)
			return callErr
		}); err != nil {
			return err
		}
		next := page.Pagination.AfterCursor
		if seenSessions[next] {
			return channelclient.InvalidPagination(errors.ErrUpstream.New("Session cursor did not advance"))
		}
		for _, raw := range page.Items {
			row, err := SessionValue(raw, id)
			if err != nil {
				return sourceError(err)
			}
			if err = db.SaveBackupSession(ctx, e.handle, row, now); err != nil {
				return err
			}
			b.owner.sessionTargets.Observe(id, row.ID, row.GroupID, row.ContactID, true, obsEpoch, obsSeq)
			if !base.IsLocalAgentChannelType(info.ChannelType) && !row.LastMessageTime.IsZero() {
				ts := row.LastMessageTime
				if row.GroupID != "" {
					sessionActivities = append(sessionActivities, model.IdentityActivity{
						Kind:       model.IdentityKindGroup,
						SourceID:   row.GroupID,
						LastName:   row.Name,
						GroupMsgAt: &ts,
					})
				} else if row.ContactID != "" {
					sessionActivities = append(sessionActivities, model.IdentityActivity{
						Kind:            model.IdentityKindContact,
						SourceID:        row.ContactID,
						LastName:        row.Name,
						DirectSessionAt: &ts,
					})
				}
			}
		}
		if next == "" {
			break
		}
		seenSessions[next] = true
		cursor = next
	}
	if len(sessionActivities) > 0 {
		if err := b.owner.store.RecordIdentityActivity(ctx, id, sessionActivities); err != nil {
			return err
		}
	}
	for {
		pending := false
		for after := ""; ; {
			rows, err := db.BackupSessions(ctx, e.handle, after, 100)
			if err != nil {
				return err
			}
			for _, row := range rows {
				after = row.Session.ID
				if row.Progress.RecentThrough.Before(now) || !row.Progress.RecentEnd.IsZero() {
					if row.Progress.RecentEnd.IsZero() {
						row.Progress.RecentEnd = now
					}
					if err = b.page(ctx, client, info, e, &row, true, e.cursorSet("recent:"+row.Session.ID)); err != nil {
						return err
					}
					if !row.Progress.RecentEnd.IsZero() || row.Progress.RecentThrough.Before(now) {
						pending = true
					}
				}
				if !row.Progress.HistoryComplete {
					if err = b.page(ctx, client, info, e, &row, false, e.cursorSet("history:"+row.Session.ID)); err != nil {
						return err
					}
					if !row.Progress.HistoryComplete {
						pending = true
					}
				}
			}
			if len(rows) < 100 {
				break
			}
		}
		if !pending {
			break
		}
	}
	return b.media(ctx, e)
}

func (e *backupEntry) cursorSet(key string) map[string]bool {
	if e.pageSeen == nil {
		e.pageSeen = make(map[string]map[string]bool)
	}
	set := e.pageSeen[key]
	if set == nil {
		set = make(map[string]bool)
		e.pageSeen[key] = set
	}
	return set
}

// page cannot overwrite or resurrect a message changed by an event while the source request was in flight.
func (b *backupManager) page(ctx context.Context, client *channelclient.Client, info model.Channel, e *backupEntry, row *model.BackupSession, recent bool, seen map[string]bool) error {
	e.pageMu.Lock()
	e.pageSession, e.pageTouched = row.Session.ID, make(map[string]bool)
	e.pageMu.Unlock()
	defer func() {
		e.pageMu.Lock()
		e.pageSession, e.pageTouched = "", nil
		e.pageMu.Unlock()
	}()
	q := channelclient.MessageQuery{SessionID: row.Session.ID, Limit: 100, Before: cmp.Or(row.Progress.HistoryCursor, "END")}
	if recent {
		q.Start = row.Progress.RecentThrough.Format(time.RFC3339Nano)
		q.End = row.Progress.RecentEnd.Format(time.RFC3339Nano)
		q.Before = cmp.Or(row.Progress.RecentCursor, "END")
	}
	var page channelclient.MessagePage
	err := b.callSlot(ctx, func() error { var err error; page, err = client.ListMessages(ctx, q); return err })
	if err != nil {
		return err
	}
	cursor := page.Pagination.BeforeCursor
	if seen[cursor] {
		return channelclient.InvalidPagination(errors.ErrUpstream.New("Message cursor did not advance"))
	}
	rows := make([]model.Message, 0, len(page.Items))
	for _, raw := range page.Items {
		value, err := MessageValue(raw, info.ID, info.SelfID)
		if err != nil {
			return sourceError(err)
		}
		if value.SessionID != row.Session.ID {
			return errors.ErrUpstream.New("Message belongs to a different session")
		}
		rows = append(rows, value)
	}
	if recent {
		row.Progress.RecentCursor = page.Pagination.BeforeCursor
		if !page.Pagination.HasMoreBefore {
			row.Progress.RecentThrough = row.Progress.RecentEnd
			row.Progress.RecentEnd = time.Time{}
			row.Progress.RecentCursor = ""
		}
	} else {
		row.Progress.HistoryCursor = page.Pagination.BeforeCursor
		row.Progress.HistoryComplete = !page.Pagination.HasMoreBefore
		if page.Total != nil {
			row.Progress.Total = page.Total
		}
		if len(rows) > 0 {
			row.Progress.HistoryThrough = rows[0].Time
		}
	}
	e.pageMu.Lock()
	defer e.pageMu.Unlock()
	rows = slices.DeleteFunc(rows, func(m model.Message) bool { return e.pageTouched[m.ID] })
	if err := db.SaveBackupPage(ctx, e.handle, *row, rows); err != nil {
		return err
	}
	if !base.IsLocalAgentChannelType(info.ChannelType) && row.Session.GroupID != "" && len(rows) > 0 {
		var groupSpeakers []model.IdentityActivity
		for _, m := range rows {
			if m.SenderID == "" || m.IsSelf || m.Time.IsZero() {
				continue
			}
			ts := m.Time
			groupSpeakers = append(groupSpeakers, model.IdentityActivity{
				Kind:       model.IdentityKindContact,
				SourceID:   m.SenderID,
				LastName:   m.SenderName,
				GroupMsgAt: &ts,
			})
		}
		if len(groupSpeakers) > 0 {
			if err := b.owner.store.RecordIdentityActivity(ctx, info.ID, groupSpeakers); err != nil {
				return err
			}
		}
	}
	if cursor == "" {
		clear(seen)
	} else {
		seen[cursor] = true
	}
	return nil
}

// media leaves failed attachments visible without failing or rolling back text history.
func (b *backupManager) media(ctx context.Context, e *backupEntry) error {
	for after := ""; ; {
		var rows []model.BackupFile
		if err := e.handle.Read().WithContext(ctx).Where("url > ? AND downloaded = ?", after, false).Order("url").Limit(100).Find(&rows).Error; err != nil {
			return err
		}
		for _, m := range rows {
			after = m.URL
			err := b.callSlot(ctx, func() error { return b.download(ctx, e, &m) })
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				m.Error = errors.Describe(err).Message
			} else {
				m.Error = ""
			}
			if err := e.handle.Write().WithContext(ctx).Save(&m).Error; err != nil {
				return err
			}
		}
		if len(rows) < 100 {
			return nil
		}
	}
}

func (b *backupManager) download(ctx context.Context, e *backupEntry, m *model.BackupFile) error {
	if b.files == nil {
		return errors.ErrUnavailable.New("File reader is unavailable")
	}
	response, err := b.files.Open(ctx, m.URL, e.channelID)
	if errors.Is(err, errors.ErrNotFound) || errors.Is(err, errors.ErrUnavailable) {
		return errors.ErrConflict.Wrap(errFileDeferred, "Shared file is not available yet; backup will retry.")
	}
	if err != nil {
		return err
	}
	body := response.Body
	m.MIMEType = response.Header.Get("Content-Type")
	defer body.Close()
	path := filepath.Join("files", fmt.Sprintf("%x", sha256.Sum256([]byte(m.URL))))
	temp, err := os.OpenFile(filepath.Join(e.dir, "files", ".download-"+rand.Text()), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	size, copyErr := io.Copy(temp, body)
	closeErr := temp.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if err = os.Rename(temp.Name(), filepath.Join(e.dir, path)); err != nil {
		return err
	}
	m.Path = filepath.ToSlash(path)
	m.Size = size
	m.Downloaded = true
	return nil
}

// errFileDeferred means a global file is unregistered or not ready; the row remains undownloaded for a later backup cycle to retry.
var errFileDeferred = stderrors.New("shared file is not available yet")
