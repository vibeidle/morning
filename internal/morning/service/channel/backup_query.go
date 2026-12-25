package channel

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/rs/zerolog"
	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

func backupCursor(raw string, local bool) (string, error) {
	if raw == "" || raw == "END" {
		return raw, nil
	}
	data, err := base64.RawURLEncoding.DecodeString(raw)
	var v []string
	if err != nil || json.Unmarshal(data, &v) != nil || len(v) != 3 || v[0] != "1" {
		return "", errors.ErrInvalidArgument.New("Invalid pagination cursor")
	}
	source := "s"
	if local {
		source = "b"
	}
	if v[1] != source {
		return "", errors.ErrConflict.New("Message source changed; restart pagination")
	}
	return v[2], nil
}
func pageCursor(raw string, local bool) string {
	if raw == "" {
		return ""
	}
	source := "s"
	if local {
		source = "b"
	}
	data, _ := json.Marshal([3]string{"1", source, raw})
	return base64.RawURLEncoding.EncodeToString(data)
}
func pagePagination(p base.Pagination, local bool) base.Pagination {
	p.BeforeCursor = pageCursor(p.BeforeCursor, local)
	p.AfterCursor = pageCursor(p.AfterCursor, local)
	return p
}

func (s *Service) offlineBackup(ctx context.Context, id base.ChannelID, cause error) (*backupEntry, func(), error) {
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	_, transport := errors.AsType[*url.Error](cause)
	if s.backups == nil || !transport && (s.IsOnline(id) || !errors.Is(cause, errors.ErrUnavailable)) {
		return nil, nil, cause
	}
	e, release, err := s.backups.read(ctx, id)
	if errors.Is(err, errors.ErrNotFound) {
		return nil, nil, cause
	}
	return e, release, err
}

func (s *Service) backupMessages(ctx context.Context, id base.ChannelID, q model.MessageQuery, cause error) (model.MessagePage, error) {
	e, release, err := s.offlineBackup(ctx, id, cause)
	if err != nil {
		return model.MessagePage{}, err
	}
	defer release()
	return s.readBackupMessages(ctx, id, e, q)
}

func (s *Service) directBackupMessages(ctx context.Context, id base.ChannelID, q model.MessageQuery) (model.MessagePage, error) {
	if ctx.Err() != nil {
		return model.MessagePage{}, ctx.Err()
	}
	if s.backups == nil {
		return model.MessagePage{}, errors.ErrNotFound.New("No local message backup is available for this Channel.")
	}
	e, release, err := s.backups.read(ctx, id)
	if err != nil {
		if errors.Is(err, errors.ErrNotFound) {
			return model.MessagePage{}, errors.ErrNotFound.New("No local message backup is available for this Channel.")
		}
		return model.MessagePage{}, err
	}
	defer release()
	return s.readBackupMessages(ctx, id, e, q)
}

func (s *Service) readBackupMessages(ctx context.Context, id base.ChannelID, e *backupEntry, q model.MessageQuery) (model.MessagePage, error) {
	var err error
	q.After, err = backupCursor(q.After, true)
	if err == nil {
		q.Before, err = backupCursor(q.Before, true)
	}
	if err != nil {
		return model.MessagePage{}, err
	}
	page, err := db.New(e.handle).StoredMessages(ctx, id, q)
	page.Pagination = pagePagination(page.Pagination, true)
	page.FromBackup = true
	return page, err
}

// A missing copy cannot establish that the offline source record does not exist.
func backupReadError(err, cause error) error {
	if errors.Is(err, errors.ErrNotFound) || errors.Is(err, gorm.ErrRecordNotFound) || errors.Is(err, os.ErrNotExist) {
		if errors.Is(cause, model.ErrChannelOffline) {
			return model.ErrChannelOffline.Wrap(cause, "Source is unavailable and no backup copy is available.")
		}
		return errors.ErrUnavailable.Wrap(cause, "Source is unavailable and no backup copy is available.")
	}
	return err
}

func (s *Service) backupMessage(ctx context.Context, id base.ChannelID, session, key string, cause error) (model.Message, error) {
	e, release, err := s.offlineBackup(ctx, id, cause)
	if err != nil {
		return model.Message{}, err
	}
	defer release()
	row, err := db.New(e.handle).Message(ctx, id, session, key)
	row.FromBackup = true
	return row, backupReadError(err, cause)
}
func (s *Service) backupSession(ctx context.Context, id base.ChannelID, key string, cause error) (model.Session, error) {
	e, release, err := s.offlineBackup(ctx, id, cause)
	if err != nil {
		return model.Session{}, err
	}
	defer release()
	row, err := db.ReadBackupSession(ctx, e.handle, key)
	row.Session.Backup = &row.Progress
	row.Session.FromBackup = true
	return row.Session, backupReadError(err, cause)
}
func (s *Service) backupSessions(ctx context.Context, id base.ChannelID, after, before string, limit int, cause error) (model.SessionPage, error) {
	e, release, err := s.offlineBackup(ctx, id, cause)
	if err != nil {
		return model.SessionPage{}, err
	}
	defer release()
	after, err = backupCursor(after, true)
	if err == nil {
		before, err = backupCursor(before, true)
	}
	if err != nil {
		return model.SessionPage{}, err
	}
	page, err := db.New(e.handle).Sessions(ctx, id, after, before, limit)
	for i := range page.Items {
		row, readErr := db.ReadBackupSession(ctx, e.handle, page.Items[i].ID)
		if readErr != nil {
			return model.SessionPage{}, readErr
		}
		page.Items[i].Backup = &row.Progress
	}
	page.FromBackup = true
	page.Pagination = pagePagination(page.Pagination, true)
	return page, err
}

// backupSubsession reads a backed-up subsession, falling back to the anchor message's subsessions array when no row exists.
func (s *Service) backupSubsession(ctx context.Context, id base.ChannelID, sessionID, subsessionID string, cause error) (model.Subsession, bool, error) {
	e, release, err := s.offlineBackup(ctx, id, cause)
	if err != nil {
		return model.Subsession{}, false, err
	}
	defer release()
	row, err := db.ReadBackupSubsession(ctx, e.handle, id, sessionID, subsessionID)
	if errors.Is(err, errors.ErrNotFound) {
		row, err = db.ReadBackupSubsessionFromAnchor(ctx, e.handle, id, sessionID, subsessionID)
	}
	if err != nil {
		return model.Subsession{}, false, backupReadError(err, cause)
	}
	return row, true, nil
}

// saveBackupSubsession saves online results to an existing backup; disabled backups or ordinary write failures do not affect reads, but subsession graph integrity violations are still rejected.
func (s *Service) saveBackupSubsession(ctx context.Context, id base.ChannelID, row model.Subsession) error {
	if s.backups == nil {
		return nil
	}
	e, release, err := s.backups.writeLease(ctx, id, false)
	if errors.Is(err, errors.ErrNotFound) {
		return nil
	}
	if err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn().Str("channelID", string(id)), err).Msg("Backup unavailable for live subsession")
		return nil
	}
	defer release()
	if err = db.SaveBackupSubsession(ctx, e.handle, row); err != nil {
		if errors.Is(err, model.ErrInvalidSubsessionGraph) {
			return err
		}
		xlog.WithError(zerolog.Ctx(ctx).Warn().Str("channelID", string(id)), err).Msg("Live subsession backup failed")
	}
	return nil
}

func (s *Service) sessionProgress(ctx context.Context, id base.ChannelID, rows []model.Session) (err error) {
	defer func() {
		if err != nil && ctx.Err() == nil {
			xlog.WithError(zerolog.Ctx(ctx).Warn().Str("channelID", string(id)), err).Msg("Backup progress unavailable for live sessions")
			err = nil
		}
	}()
	if s.backups == nil {
		return nil
	}
	e, release, err := s.backups.read(ctx, id)
	if errors.Is(err, errors.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	defer release()
	for i := range rows {
		row, err := db.ReadBackupSession(ctx, e.handle, rows[i].ID)
		if errors.Is(err, errors.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		rows[i].Backup = &row.Progress
	}
	return nil
}

// ReadBackup executes a read-only callback against an existing local backup database without triggering DDL.
// Returns exists=false when no backup file exists on disk for id.
func (s *Service) ReadBackup(ctx context.Context, id base.ChannelID, fn func(*database.Handle, db.BackupIndexState) error) (bool, error) {
	if s == nil || s.backups == nil || id == "" {
		return false, nil
	}
	h, idx, release, err := s.backups.readSnapshot(ctx, id)
	if errors.Is(err, errors.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer release()
	return true, fn(h, idx)
}

// ListSessionsReadOnly queries an online Channel's sessions with filter without writing tool_calls or activity rows.
func (s *Service) ListSessionsReadOnly(ctx context.Context, id base.ChannelID, after, filter string, limit int) (model.SessionPage, error) {
	if s == nil || id == "" {
		return model.SessionPage{}, errors.ErrUnavailable
	}
	if err := authorizeChannelReadOnly(ctx, id); err != nil {
		return model.SessionPage{}, err
	}
	if _, remote, err := s.remoteRow(ctx, id); err != nil {
		return model.SessionPage{}, err
	} else if remote {
		return s.remoteListSessions(ctx, id, after, "", filter, limit)
	}
	client, err := s.GetClient(id)
	if err != nil {
		return model.SessionPage{}, err
	}
	parsed, err := channelclient.ParseSessionFilter(filter)
	if err != nil {
		return model.SessionPage{}, err
	}
	if !parsed.Empty() {
		if err := s.validateSessionFilter(id, filter); err != nil {
			return model.SessionPage{}, err
		}
	}
	obsEpoch, obsSeq := s.sessionTargets.BeginObservation(id)
	page, err := client.ListSessions(withSkipToolLog(ctx), after, "", parsed, limit)
	if err != nil {
		return model.SessionPage{}, err
	}
	items := make([]model.Session, 0, len(page.Items))
	for _, raw := range page.Items {
		item, err := SessionValue(raw, id)
		if err != nil {
			return model.SessionPage{}, sourceError(err)
		}
		s.sessionTargets.Observe(id, item.ID, item.GroupID, item.ContactID, true, obsEpoch, obsSeq)
		items = append(items, item)
	}
	return model.SessionPage{Items: items, Pagination: page.Pagination}, nil
}

// ListMessagesReadOnly queries an online Channel's messages purely read-only without writing tool_calls or activity rows.
func (s *Service) ListMessagesReadOnly(ctx context.Context, id base.ChannelID, q model.MessageQuery) (model.MessagePage, error) {
	if s == nil || id == "" {
		return model.MessagePage{}, errors.ErrUnavailable
	}
	if err := authorizeChannelReadOnly(ctx, id); err != nil {
		return model.MessagePage{}, err
	}
	if q.After == "END" || !base.ValidKey(q.SessionID) || q.SubsessionID != "" && !base.ValidKey(q.SubsessionID) || q.Limit < 0 || q.Limit > 500 || len(q.After) > 8192 || len(q.Before) > 8192 || q.After != "" && q.Before != "" || q.SenderID != "" && !base.ValidKey(q.SenderID) || q.Type != "" && !base.ValidKey(q.Type) || utf8.RuneCountInString(q.Keyword) > 4096 {
		return model.MessagePage{}, errors.ErrInvalidArgument
	}
	if q.Keyword != "" {
		return model.MessagePage{}, errors.ErrInvalidArgument.New("The source does not support keyword filtering; use the Channel's search tool.")
	}
	if row, remote, err := s.remoteRow(ctx, id); err != nil {
		return model.MessagePage{}, err
	} else if remote {
		return s.remoteListMessages(ctx, id, row.SelfID, q)
	}
	client, selfID, err := s.clientWithSelfID(id)
	if err != nil {
		return model.MessagePage{}, err
	}
	request := channelclient.MessageQuery{
		SessionID:    q.SessionID,
		SubsessionID: q.SubsessionID,
		Start:        q.Start,
		End:          q.End,
		After:        q.After,
		Before:       q.Before,
		Limit:        q.Limit,
		Type:         q.Type,
		SenderID:     q.SenderID,
	}
	request.After, err = backupCursor(q.After, false)
	if err == nil {
		request.Before, err = backupCursor(q.Before, false)
	}
	if err != nil {
		return model.MessagePage{}, err
	}
	page, err := client.ListMessages(withSkipToolLog(ctx), request)
	if err != nil {
		return model.MessagePage{}, err
	}
	return messagePageValue(page, id, selfID)
}

// ListIdentitySessionsOnline queries an online Channel's sessions for one contact or group purely read-only
// (zero tool_calls or activity writes), using server-side contactID/groupID filters when declared or the
// shared in-memory online session catalog (and session.get fast path) otherwise.
func (s *Service) ListIdentitySessionsOnline(ctx context.Context, id base.ChannelID, kind, sourceID string, limit int) ([]model.Session, bool, error) {
	if s == nil || id == "" || sourceID == "" {
		return nil, false, errors.ErrUnavailable
	}
	if err := authorizeChannelReadOnly(ctx, id); err != nil {
		return nil, false, err
	}
	if limit <= 0 {
		limit = 20
	}
	targetFilter := targetFilterString(kind, sourceID)
	if targetFilter != "" && s.validateSessionFilter(id, targetFilter) == nil {
		return s.listIdentitySessionsFiltered(ctx, id, kind, sourceID, targetFilter, limit)
	}
	resolved, complete, err := s.ResolveIdentitySessionsOnline(ctx, id, []model.SessionTargetQuery{{Kind: kind, SourceID: sourceID}})
	if err != nil {
		return nil, false, err
	}
	matched := resolved[model.SessionTargetKey{Kind: kind, SourceID: sourceID}]
	if len(matched) > limit {
		return matched[:limit], false, nil
	}
	return matched, complete, nil
}

func compareSessionDesc(a, b model.Session) int {
	aNull := a.LastMessageTime.IsZero()
	bNull := b.LastMessageTime.IsZero()
	if aNull != bNull {
		if aNull {
			return 1
		}
		return -1
	}
	if !aNull && !a.LastMessageTime.Equal(b.LastMessageTime) {
		if a.LastMessageTime.After(b.LastMessageTime) {
			return -1
		}
		return 1
	}
	return cmp.Compare(a.ID, b.ID)
}

type backupBody struct {
	file    *os.File
	release func()
	once    sync.Once
	err     error
}

func (b *backupBody) Read(p []byte) (int, error) { return b.file.Read(p) }
func (b *backupBody) Close() error {
	b.once.Do(func() { b.err = b.file.Close(); b.release() })
	return b.err
}

// backupFile holds the media lease until the response body closes or the request is canceled.
func (s *Service) backupFile(ctx context.Context, id base.ChannelID, key, method string, header http.Header, cause error) (*http.Response, error) {
	e, release, err := s.offlineBackup(ctx, id, cause)
	if err != nil {
		return nil, err
	}
	var m model.BackupFile
	err = e.handle.Read().WithContext(ctx).Where("source_id = ? AND downloaded = ?", key, true).First(&m).Error
	if err != nil {
		release()
		return nil, backupReadError(err, cause)
	}
	f, err := os.Open(filepath.Join(e.dir, m.Path))
	if err != nil {
		release()
		return nil, backupReadError(err, cause)
	}
	info, statErr := f.Stat()
	if statErr != nil || !info.Mode().IsRegular() || info.Size() != m.Size {
		f.Close()
		release()
		return nil, errors.ErrUnavailable.Wrap(cause, "Backup file is missing or incomplete.")
	}
	respHeader := http.Header{
		"Content-Type":     []string{m.MIMEType},
		"Accept-Ranges":    []string{"bytes"},
		"X-Morning-Source": []string{"backup"},
	}
	if method == http.MethodHead {
		_ = f.Close()
		release()
		respHeader.Set("Content-Length", strconv.FormatInt(m.Size, 10))
		return &http.Response{
			StatusCode:    http.StatusOK,
			Status:        "200 OK",
			Proto:         "HTTP/1.1",
			ProtoMajor:    1,
			ProtoMinor:    1,
			Header:        respHeader,
			ContentLength: m.Size,
			Body:          http.NoBody,
		}, nil
	}
	if header != nil && strings.TrimSpace(header.Get("If-Range")) == "" {
		if rawRange := strings.TrimSpace(header.Get("Range")); rawRange != "" {
			start, end, ok, unsatisfiable := parseBackupByteRange(rawRange, m.Size)
			if unsatisfiable {
				_ = f.Close()
				release()
				respHeader.Set("Content-Range", fmt.Sprintf("bytes */%d", m.Size))
				return &http.Response{
					StatusCode:    http.StatusRequestedRangeNotSatisfiable,
					Status:        "416 Requested Range Not Satisfiable",
					Proto:         "HTTP/1.1",
					ProtoMajor:    1,
					ProtoMinor:    1,
					Header:        respHeader,
					ContentLength: 0,
					Body:          http.NoBody,
				}, nil
			}
			if ok {
				if _, seekErr := f.Seek(start, io.SeekStart); seekErr != nil {
					_ = f.Close()
					release()
					return nil, errors.ErrUnavailable.Wrap(cause, "Cannot seek backup file.")
				}
				length := end - start + 1
				respHeader.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, m.Size))
				respHeader.Set("Content-Length", strconv.FormatInt(length, 10))
				body := &backupBody{file: f, release: release}
				stop := context.AfterFunc(ctx, func() { _ = body.Close() })
				wrapped := &backupResponseBody{reader: io.LimitReader(body, length), body: body, stop: stop}
				return &http.Response{
					StatusCode:    http.StatusPartialContent,
					Status:        "206 Partial Content",
					Proto:         "HTTP/1.1",
					ProtoMajor:    1,
					ProtoMinor:    1,
					Header:        respHeader,
					ContentLength: length,
					Body:          wrapped,
				}, nil
			}
		}
	}
	respHeader.Set("Content-Length", strconv.FormatInt(m.Size, 10))
	body := &backupBody{file: f, release: release}
	stop := context.AfterFunc(ctx, func() { _ = body.Close() })
	wrapped := &backupResponseBody{reader: body, body: body, stop: stop}
	return &http.Response{
		StatusCode:    http.StatusOK,
		Status:        "200 OK",
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        respHeader,
		ContentLength: m.Size,
		Body:          wrapped,
	}, nil
}

func parseBackupByteRange(raw string, size int64) (start, end int64, ok, unsatisfiable bool) {
	if !strings.HasPrefix(raw, "bytes=") {
		return 0, 0, false, false
	}
	spec := strings.TrimSpace(strings.TrimPrefix(raw, "bytes="))
	if spec == "" || strings.Contains(spec, ",") {
		return 0, 0, false, false
	}
	left, right, found := strings.Cut(spec, "-")
	if !found {
		return 0, 0, false, false
	}
	left = strings.TrimSpace(left)
	right = strings.TrimSpace(right)
	if left == "" && right == "" {
		return 0, 0, false, false
	}
	if left == "" {
		suffix, err := strconv.ParseInt(right, 10, 64)
		if err != nil || suffix <= 0 {
			return 0, 0, false, false
		}
		if size <= 0 {
			return 0, 0, false, true
		}
		if suffix >= size {
			return 0, size - 1, true, false
		}
		return size - suffix, size - 1, true, false
	}
	s, err := strconv.ParseInt(left, 10, 64)
	if err != nil || s < 0 {
		return 0, 0, false, false
	}
	if size <= 0 || s >= size {
		return 0, 0, false, true
	}
	if right == "" {
		return s, size - 1, true, false
	}
	e, err := strconv.ParseInt(right, 10, 64)
	if err != nil || e < s {
		return 0, 0, false, false
	}
	if e >= size {
		e = size - 1
	}
	return s, e, true, false
}

type backupResponseBody struct {
	reader io.Reader
	body   io.ReadCloser
	stop   func() bool
}

func (b *backupResponseBody) Read(p []byte) (int, error) { return b.reader.Read(p) }
func (b *backupResponseBody) Close() error               { b.stop(); return b.body.Close() }
