package channel_test

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"strings"

	"github.com/vibeidle/morning/internal/base/channelclient"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/storage"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/morning/service/events"
	filesvc "github.com/vibeidle/morning/internal/morning/service/file"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
)

type backupSource struct {
	mu          sync.Mutex
	messages    []channelclient.MessageResp
	subsessions []channelclient.SubsessionResp
	pause       atomic.Bool
	fail        atomic.Bool
}

func (*backupSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "mock", AccountID: "backup", SelfID: "self"}, nil
}
func (s *backupSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	var data any
	if r.URL.Path == "/files/file_0000000000e008000000000000" {
		w.Header().Set("Content-Type", "image/png")
		fmt.Fprint(w, "actual-image-bytes")
		return
	}
	name, q := channeltest.Call(r)
	switch name {
	case channelclient.ToolSessionList:
		data = channelclient.SessionPage{Items: []channelclient.SessionResp{{ID: "s", Name: "session", GroupID: "g"}}}
	case channelclient.ToolSessionGet:
		data = channelclient.SessionResp{ID: "s", Name: "session", GroupID: "g"}
	case channelclient.ToolSubsessionGet:
		s.mu.Lock()
		found := false
		for _, row := range s.subsessions {
			if row.ID == q.Get("subsessionID") && row.SessionID == q.Get("sessionID") {
				data, found = row, true
				break
			}
		}
		s.mu.Unlock()
		if !found {
			w.WriteHeader(404)
			fmt.Fprint(w, `{"code":"common.not_found"}`)
			return
		}
	case channelclient.ToolMessageList:
		if s.fail.Load() {
			w.WriteHeader(500)
			fmt.Fprint(w, `{"code":"common.internal"}`)
			return
		}
		if s.pause.Load() && q.Get("before") != "" && q.Get("before") != "END" && q.Get("start") == "" {
			<-r.Context().Done()
			return
		}
		s.mu.Lock()
		rows := slices.Clone(s.messages)
		s.mu.Unlock()
		start, _ := time.Parse(time.RFC3339Nano, q.Get("start"))
		end, _ := time.Parse(time.RFC3339Nano, q.Get("end"))
		rows = slices.DeleteFunc(rows, func(m channelclient.MessageResp) bool {
			return !start.IsZero() && m.Time.Before(start) || !end.IsZero() && !m.Time.Before(end)
		})
		total := int64(len(rows))
		all := slices.Clone(rows)
		anchor := q.Get("after")
		before := q.Get("before")
		if before != "" {
			anchor = before
		}
		begin, finish := 0, len(rows)
		if anchor != "" && anchor != "END" {
			n := slices.IndexFunc(rows, func(m channelclient.MessageResp) bool { return m.ID == anchor })
			if n < 0 {
				w.WriteHeader(400)
				fmt.Fprint(w, `{"code":"common.invalid_argument"}`)
				return
			}
			if before != "" {
				finish = n
			} else {
				begin = n + 1
			}
		}
		limit, _ := strconv.Atoi(q.Get("limit"))
		if limit == 0 {
			limit = 100
		}
		if before != "" || q.Get("after") == "" && q.Get("start") == "" {
			begin = max(begin, finish-limit)
		} else {
			finish = min(finish, begin+limit)
		}
		rows = rows[begin:finish]
		p := base.Pagination{}
		if len(rows) > 0 {
			p.HasMoreBefore = begin > 0
			p.HasMoreAfter = finish < len(all)
			if p.HasMoreBefore {
				p.BeforeCursor = rows[0].ID
			}
			if p.HasMoreAfter {
				p.AfterCursor = rows[len(rows)-1].ID
			}
		}
		data = channelclient.MessagePage{Items: rows, Total: &total, Pagination: p}

	case "/files/file_0000000000e008000000000000":
		w.Header().Set("Content-Type", "image/png")
		fmt.Fprint(w, "actual-image-bytes")
		return
	default:
		w.WriteHeader(404)
		fmt.Fprint(w, `{"code":"common.not_found"}`)
		return
	}
	_ = json.MarshalWrite(w, struct {
		Code string `json:"code"`
		Data any    `json:"data"`
	}{Code: "ok", Data: data})
}

func waitBackup(t *testing.T, fn func() bool) {
	t.Helper()
	deadline := time.NewTimer(8 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if fn() {
			return
		}
		select {
		case <-deadline.C:
			t.Fatal("backup did not reach expected state")
		case <-ticker.C:
		}
	}
}

func TestMessageBackupPauseResumeOfflineAndCleanup(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, main *database.Handle) {
		ctx := model.WithToolCaller(t.Context(), "user", "backup-reader")
		home := t.TempDir()
		fileID := base.NewFileID()
		objects, err := storage.NewService(baseconf.StorageConfig{Items: []baseconf.StorageItem{{ID: "local", Type: "local", Config: map[string]any{"base_path": filepath.Join(home, "files")}}}})
		if err != nil {
			t.Fatal(err)
		}
		files := filesvc.New(store, objects, nil, nil, "")
		if _, err := files.Upload(ctx, &model.File{ID: fileID, Name: "global.txt"}, strings.NewReader("global shared bytes")); err != nil {
			t.Fatal(err)
		}
		makeService := func() *channel.Service {
			s, err := channel.New(4, channel.ToolConfig{Timeout: 2 * time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, store, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			files.SetResolver(s, "", time.Second)
			if err = s.StartBackups(ctx, home, files); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := s.Close(); err != nil {
					t.Error(err)
				}
			})
			return s
		}
		service := makeService()
		source := &backupSource{}
		at := time.Now().UTC().Add(-24 * time.Hour)
		for i := range 205 {
			source.messages = append(source.messages, channelclient.MessageResp{ID: fmt.Sprintf("m%03d", i), SessionID: "s", SenderID: "self", IsSelf: true, Type: "text", Content: fmt.Sprintf("Hello %%_ %d", i), Time: at.Add(time.Duration(i) * time.Second)})
		}
		wire := channeltest.Connect(t, service, source, nil)
		rows, err := service.ListChannels(ctx, model.Page{})
		if err != nil {
			t.Fatal(err)
		}
		id := rows[0].ID
		source.messages[204].Media = []base.Media{{URL: "media://file_0000000000e008000000000000/native.png", Type: "image"}, {URL: "media://file_0000000000e008000000000001/missing", Type: "file"}, {URL: "media://" + string(fileID), Type: "file"}}
		if err = store.SaveContact(ctx, model.Contact{ID: "c", ChannelID: id, Name: "Alice"}); err != nil {
			t.Fatal(err)
		}
		if err = store.SaveGroup(ctx, model.Group{ID: "g", ChannelID: id, Name: "Team"}, []model.GroupMember{{ChannelID: id, GroupID: "g", ContactID: "c", NickName: "Alice in group"}}); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(home, "backup", string(id))
		path := filepath.Join(dir, "db", "backup.db")
		if _, err = os.Stat(dir); !os.IsNotExist(err) {
			t.Fatal("disabled backup created directory", err)
		}
		source.pause.Store(true)
		if _, err = service.UpdateMessageBackup(ctx, id, true); err != nil {
			t.Fatal(err)
		}
		waitBackup(t, func() bool {
			p, err := service.MessageBackupProgress(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			return p.MessageCount == 100
		})
		if _, err = service.UpdateMessageBackup(ctx, id, false); err != nil {
			t.Fatal(err)
		}
		p, err := service.MessageBackupProgress(ctx, id)
		if err != nil || p.MessageCount != 100 || p.Status != "disabled" {
			t.Fatal("pause", p, err)
		}
		if main.Read().Migrator().HasTable(&model.Session{}) || main.Read().Migrator().HasTable(&model.Message{}) {
			t.Fatal("backup created source archive tables in the business database")
		}
		source.mu.Lock()
		source.messages = append(source.messages, channelclient.MessageResp{ID: "new", SessionID: "s", Type: "text", Content: "while disabled", Time: time.Now().UTC()})
		source.mu.Unlock()
		source.pause.Store(false)
		if _, err = service.UpdateMessageBackup(ctx, id, true); err != nil {
			t.Fatal(err)
		}
		waitBackup(t, func() bool {
			p, err = service.MessageBackupProgress(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if p.Status == "error" {
				t.Fatal(p)
			}
			return p.Status == "ready" && p.MessageCount == 206
		})
		if p.CompletedSessions != 1 || p.FileCount != 3 || p.DownloadedFiles != 2 || p.FailedFiles != 1 {
			t.Fatal("media or history coverage", p)
		}
		session, err := service.GetSession(ctx, id, "s")
		if err != nil || session.Backup == nil || !session.Backup.HistoryComplete || session.Backup.RecentThrough.IsZero() {
			t.Fatal("session progress", session, err)
		}
		if _, err = service.UpdateMessageBackup(ctx, id, false); err != nil {
			t.Fatal(err)
		}
		nextTime := time.Now().UTC()
		source.mu.Lock()
		source.messages[len(source.messages)-1].Time = nextTime
		source.messages[len(source.messages)-1].Content = "second recent cycle"
		source.mu.Unlock()
		if _, err = service.UpdateMessageBackup(ctx, id, true); err != nil {
			t.Fatal(err)
		}
		waitBackup(t, func() bool {
			p, e := service.MessageBackupProgress(ctx, id)
			if e != nil || p.Status == "error" {
				t.Fatal(p, e)
			}
			v, e := service.GetSession(ctx, id, "s")
			return e == nil && p.Status == "ready" && v.Backup != nil && v.Backup.RecentThrough.After(nextTime)
		})
		if _, err = service.UpdateMessageBackup(ctx, id, true); err != nil {
			t.Fatal(err)
		}
		if _, err = service.UpdateMessageBackup(ctx, id, false); err != nil {
			t.Fatal(err)
		}
		source.fail.Store(true)
		if _, err = service.ListMessages(ctx, id, model.MessageQuery{SessionID: "s"}); !errors.Is(err, errors.ErrUpstream) {
			t.Fatal("online error was masked by backup", err)
		}
		source.fail.Store(false)
		online, err := service.ListMessages(ctx, id, model.MessageQuery{SessionID: "s", Limit: 2})
		if err != nil {
			t.Fatal(err)
		}
		_ = wire.Close()
		waitBackup(t, func() bool { return !service.IsOnline(id) })
		if _, err = service.ListMessages(ctx, id, model.MessageQuery{SessionID: "s", Before: online.Pagination.BeforeCursor}); !errors.Is(err, errors.ErrConflict) {
			t.Fatal("source cursor accepted offline", err)
		}
		page, err := service.ListMessages(ctx, id, model.MessageQuery{SessionID: "s", Limit: 2, Before: "END"})
		if err != nil || !page.FromBackup || len(page.Items) != 2 || page.Items[0].ID != "m204" || !page.Items[0].IsSelf || page.Items[1].ID != "new" || page.Items[1].IsSelf {
			t.Fatal("offline latest", page, err)
		}
		next, err := service.ListMessages(ctx, id, model.MessageQuery{SessionID: "s", Limit: 2, Before: page.Pagination.BeforeCursor})
		if err != nil || next.Items[1].ID != "m203" {
			t.Fatal("offline cursor", next, err)
		}
		filtered, err := service.ListMessages(ctx, id, model.MessageQuery{SessionID: "s", Keyword: "%_", Limit: 500})
		if err != nil || len(filtered.Items) != 205 {
			t.Fatal("literal filter", len(filtered.Items), err)
		}
		detail, err := service.GetMessage(ctx, id, "s", "new")
		if err != nil || detail.Content != "second recent cycle" || !detail.FromBackup {
			t.Fatal(detail, err)
		}
		if _, err := service.ListSubmessages(ctx, id, model.SubmessageQuery{SessionID: "s", MessageID: "new"}); !errors.Is(err, errors.ErrUnavailable) {
			t.Fatalf("offline submessages: %v", err)
		}
		if err = service.Close(); err != nil {
			t.Fatal(err)
		}
		service = makeService()
		sessions, err := service.ListSessions(ctx, id, "", "", "", 100)
		if err != nil || !sessions.FromBackup || len(sessions.Items) != 1 || sessions.Items[0].Backup.MessageCount != 206 {
			t.Fatal("reopen", sessions, err)
		}
		cfg := database.DefaultConfig(database.SQLite)
		cfg.SQLite.Path = path
		portable, err := database.Open(ctx, cfg, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		contact, err := db.New(portable).Contact(ctx, string(id), "c")
		if err != nil || contact.Name != "Alice" {
			t.Fatal("portable contact", contact, err)
		}
		members, _, err := db.New(portable).Members(ctx, string(id), "g", "", model.Page{})
		if err != nil || len(members) != 1 || members[0].NickName != "Alice in group" {
			t.Fatal("portable members", members, err)
		}
		var copied model.BackupFile
		if err = portable.Read().Where("url = ?", "media://"+string(fileID)).First(&copied).Error; err != nil || !copied.Downloaded {
			t.Fatal("global file not copied", copied, err)
		}
		bytes, err := os.ReadFile(filepath.Join(dir, copied.Path))
		if err != nil || string(bytes) != "global shared bytes" {
			t.Fatal("portable global file", err)
		}
		_ = portable.Close()
		ref, err := mediaref.Parse("media://file_0000000000e008000000000000")
		if err != nil {
			t.Fatal(err)
		}
		response, err := service.GetFile(ctx, id, http.MethodGet, ref, nil)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(response.Body)
		if err != nil || string(data) != "actual-image-bytes" {
			t.Fatal("media bytes", string(data), err)
		}
		done := make(chan error, 1)
		go func() { done <- service.DeleteMessageBackup(ctx, id) }()
		other, err := store.EnsureChannel(ctx, "mock", "other-backup")
		if err != nil {
			t.Fatal(err)
		}
		checked := make(chan error, 1)
		go func() { _, err := service.MessageBackupProgress(ctx, other.ID); checked <- err }()
		select {
		case err := <-checked:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			response.Body.Close()
			t.Fatal("cleanup blocked another channel")
		}
		response.Body.Close()
		if err = <-done; err != nil {
			t.Fatal(err)
		}
		if _, err = os.Stat(dir); !os.IsNotExist(err) {
			t.Fatal("directory retained", err)
		}
		if err = service.DeleteMessageBackup(ctx, id); err != nil {
			t.Fatal("idempotent cleanup", err)
		}
		if data, err := os.ReadFile(filepath.Join(home, "files", string(fileID)+".txt")); err != nil || string(data) != "global shared bytes" {
			t.Fatal("cleanup changed shared File", err)
		}
		if _, err = service.ListMessages(ctx, id, model.MessageQuery{SessionID: "s"}); !errors.Is(err, errors.ErrUnavailable) {
			t.Fatal("deleted backup still readable", err)
		}

	})
}

func TestBackupPageRejectsInvalidMediaAndCurrentEvent(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Parallel()
	ctx := t.Context()
	cfg := database.DefaultConfig(database.SQLite)
	cfg.SQLite.Path = filepath.Join(t.TempDir(), "backup.db")
	h, err := database.Open(ctx, cfg, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Error(err)
		}
	})
	if err = db.InitBackup(ctx, h); err != nil {
		t.Fatal(err)
	}
	id := base.NewChannelID()
	now := time.Now().UTC()
	session := model.Session{ChannelID: id, ID: "s"}
	if err = db.SaveBackupSession(ctx, h, session, now); err != nil {
		t.Fatal(err)
	}
	row, err := db.ReadBackupSession(ctx, h, "s")
	if err != nil {
		t.Fatal(err)
	}
	row.Progress.HistoryCursor = "next"
	row.Progress.HistoryThrough = now
	media, _ := sqltype.EncodeJSON([]base.Media{{URL: "media://file_0000000000e008000000000000/a%20b", Type: "file"}})
	message := model.Message{ChannelID: id, SessionID: "s", ID: "m", Time: now, Content: "before", IsSelf: true, Media: media}
	if err = db.SaveBackupPage(ctx, h, row, []model.Message{message}); err != nil {
		t.Fatal(err)
	}
	row, err = db.ReadBackupSession(ctx, h, "s")
	if err != nil || row.Progress.HistoryCursor != "next" || row.Progress.MessageCount != 1 {
		t.Fatal("checkpoint", row, err)
	}
	row.Progress.HistoryCursor = "bad"
	invalid := message
	invalid.ID = "invalid"
	invalid.Media = sqltype.JSON{}
	if err = db.SaveBackupPage(ctx, h, row, []model.Message{invalid}); err == nil {
		t.Fatal("invalid media committed")
	}
	saved, err := db.ReadBackupSession(ctx, h, "s")
	if err != nil || saved.Progress.HistoryCursor != "next" || saved.Progress.MessageCount != 1 {
		t.Fatal("checkpoint advanced after validation rejection", saved, err)
	}
	message.Content = ""
	message.IsSelf = false
	if err = db.SaveBackupEvent(ctx, h, message, false); err != nil {
		t.Fatal(err)
	}
	value, err := db.New(h).Message(ctx, id, "s", "m")
	if err != nil || value.Content != "" || value.IsSelf {
		t.Fatal("zero overwrite", value, err)
	}
	if err = db.SaveBackupEvent(ctx, h, message, true); err != nil {
		t.Fatal(err)
	}
	saved, err = db.ReadBackupSession(ctx, h, "s")
	if err != nil || saved.Progress.MessageCount != 0 {
		t.Fatal("removed count", saved, err)
	}
}

// pausedBackupSource retains a fetched history response so a message can be removed through the real reporting entry point in the meantime.
type pausedBackupSource struct {
	source  *backupSource
	entered chan struct{}
	release chan struct{}
}

func (s *pausedBackupSource) Info(ctx context.Context) (model.Channel, error) {
	return s.source.Info(ctx)
}
func (s *pausedBackupSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(raw))
	name, q := channeltest.Call(r)
	r.Body = io.NopCloser(bytes.NewReader(raw))
	if name != channelclient.ToolMessageList || q.Get("start") != "" {
		s.source.ServeHTTP(w, r)
		return
	}
	saved := httptest.NewRecorder()
	s.source.ServeHTTP(saved, r)
	close(s.entered)
	select {
	case <-s.release:
	case <-r.Context().Done():
		return
	}
	maps.Copy(w.Header(), saved.Header())
	w.WriteHeader(saved.Code)
	_, _ = w.Write(saved.Body.Bytes())
}
func TestMessageBackupWithdrawalDuringHistoryPage(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		hub, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()
		service, err := channel.New(4, channel.ToolConfig{Timeout: 2 * time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, store, nil, hub)
		if err != nil {
			t.Fatal(err)
		}
		defer service.Close()
		home := t.TempDir()
		if err := service.StartBackups(t.Context(), home, nil); err != nil {
			t.Fatal(err)
		}
		reg, err := service.Register(t.Context(), "", true, model.Channel{ChannelType: "mock", AccountID: "backup", SelfID: "self", Finger: "fixture"})
		if err != nil {
			t.Fatal(err)
		}
		id := base.ChannelID(reg.ChannelID)
		message := channelclient.MessageResp{ID: "withdrawn", SessionID: "s", SenderID: "other", Type: "text", Content: "old", Time: time.Now().Add(-time.Hour)}
		source := &pausedBackupSource{source: &backupSource{messages: []channelclient.MessageResp{message}}, entered: make(chan struct{}), release: make(chan struct{})}
		release := sync.OnceFunc(func() { close(source.release) })
		defer release()
		wire := channeltest.Connect(t, service, source, nil)
		if _, err := service.UpdateMessageBackup(t.Context(), id, true); err != nil {
			t.Fatal(err)
		}
		select {
		case <-source.entered:
		case <-time.After(3 * time.Second):
			t.Fatal("history page not requested")
		}
		cfg := database.DefaultConfig(database.SQLite)
		cfg.SQLite.Path = filepath.Join(home, "backup", string(id), "db", "backup.db")
		saved, err := database.Open(t.Context(), cfg, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		defer saved.Close()
		emit := func(kind string, m channelclient.MessageResp) {
			t.Helper()
			var value any = m
			if kind == "message.removed" {
				value = channelclient.MessageRemoved{SessionID: m.SessionID, ID: m.ID}
			}
			raw, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			err = service.WithSession(t.Context(), id, "fixture", func(ctx context.Context, _ model.Channel) error {
				_, err := service.ReportEvent(ctx, base.ChannelEvent{ChannelType: "mock", AccountID: "backup", Type: kind, Data: raw})
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		emit("message.created", message)
		waitBackup(t, func() bool {
			p, err := service.MessageBackupProgress(t.Context(), id)
			return err == nil && p.MessageCount == 1
		})
		message.Content = "updated"
		emit("message.updated", message)
		waitBackup(t, func() bool {
			m, err := db.New(saved).Message(t.Context(), id, "s", message.ID)
			return err == nil && m.Content == "updated"
		})
		emit("message.removed", message)
		waitBackup(t, func() bool {
			p, err := service.MessageBackupProgress(t.Context(), id)
			return err == nil && p.MessageCount == 0
		})
		release()
		waitBackup(t, func() bool {
			p, err := service.MessageBackupProgress(t.Context(), id)
			return err == nil && p.Status == "ready"
		})
		if err := wire.Close(); err != nil {
			t.Fatal(err)
		}
		waitBackup(t, func() bool { return !service.IsOnline(id) })
		if _, err := service.GetMessage(t.Context(), id, "s", message.ID); !errors.Is(err, errors.ErrUnavailable) || errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("withdrawn message returned from backup: %v", err)
		}
		p, err := service.MessageBackupProgress(t.Context(), id)
		if err != nil || p.MessageCount != 0 || p.CompletedSessions != 1 {
			t.Fatalf("withdrawal changed backup progress: %+v %v", p, err)
		}
	})
}

func TestBackupThreadDoesNotAdvanceSession(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Parallel()
	ctx := t.Context()
	cfg := database.DefaultConfig(database.SQLite)
	cfg.SQLite.Path = filepath.Join(t.TempDir(), "backup.db")
	h, err := database.Open(ctx, cfg, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Error(err)
		}
	})
	if err = db.InitBackup(ctx, h); err != nil {
		t.Fatal(err)
	}
	id := base.NewChannelID()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	empty, err := sqltype.EncodeJSON([]base.Media(nil))
	if err != nil {
		t.Fatal(err)
	}
	thread := model.Message{ChannelID: id, SessionID: "s", ID: "thread", SubsessionID: "t1", Time: at, Content: "thread reply", Media: empty, Mentions: empty}
	if err = db.SaveBackupEvent(ctx, h, thread, false); err != nil {
		t.Fatal(err)
	}
	saved, err := db.ReadBackupSession(ctx, h, "s")
	if err != nil || saved.Session.Content != "" || !saved.Session.LastMessageTime.IsZero() || saved.Progress.MessageCount != 1 {
		t.Fatalf("thread advanced the backup session: %+v %v", saved.Session, err)
	}
	main := model.Message{ChannelID: id, SessionID: "s", ID: "main", Time: at.Add(time.Second), Content: "newest", Media: empty, Mentions: empty}
	if err = db.SaveBackupEvent(ctx, h, main, false); err != nil {
		t.Fatal(err)
	}
	saved, err = db.ReadBackupSession(ctx, h, "s")
	if err != nil || saved.Session.Content != "newest" || !saved.Session.LastMessageTime.Equal(main.Time) || saved.Progress.MessageCount != 2 {
		t.Fatalf("main message did not advance the backup session: %+v %v", saved.Session, err)
	}
}
