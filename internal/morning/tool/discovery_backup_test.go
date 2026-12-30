package tool

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
)

type discoveryBackupSource struct{ status atomic.Int64 }

func (*discoveryBackupSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "discovery", AccountID: "backup-owner"}, nil
}

func (s *discoveryBackupSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	name, args := channeltest.Call(r)
	if status := int(s.status.Load()); status != 0 {
		w.WriteHeader(status)
		code := "common.internal"
		switch status {
		case http.StatusBadRequest:
			code = "common.invalid_argument"
		case http.StatusUnauthorized:
			code = "common.unauthenticated"
		case http.StatusForbidden:
			code = "common.permission_denied"
		case http.StatusNotFound:
			code = "common.not_found"
		case http.StatusServiceUnavailable:
			code = "common.unavailable"
		}
		fmt.Fprintf(w, `{"code":%q}`, code)
		return
	}
	session := channelclient.SessionResp{ID: "saved-session", Name: "Retained", GroupID: "group"}
	message := channelclient.MessageResp{ID: "saved-message", SessionID: session.ID, Type: "text", Content: "retained content", Time: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Subsessions: []channelclient.SubsessionSummary{{ID: "saved-thread", Name: "Retained thread"}}}
	var data any
	switch name {
	case channelclient.ToolSessionList:
		data = channelclient.SessionPage{Items: []channelclient.SessionResp{session}}
	case channelclient.ToolMessageList:
		data = channelclient.MessagePage{Items: []channelclient.MessageResp{message}}
	case channelclient.ToolSessionGet:
		session.ID = args.Get("sessionID")
		data = session
	case channelclient.ToolMessageGet:
		message.ID = args.Get("messageID")
		data = message
	default:
		http.NotFound(w, r)
		return
	}
	if err := json.MarshalWrite(w, struct {
		Code string `json:"code"`
		Data any    `json:"data"`
	}{Code: "ok", Data: data}); err != nil {
		panic(err)
	}
}

func TestDiscoveryPausedBackupMissingCopies(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		channels, err := channelservice.New(2, channelservice.ToolConfig{Timeout: time.Second}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := channels.Close(); err != nil {
				t.Error(err)
			}
		})
		if err := channels.StartBackups(t.Context(), t.TempDir(), nil); err != nil {
			t.Fatal(err)
		}
		source := &discoveryBackupSource{}
		wire := channeltest.Connect(t, channels, source, nil)
		rows, err := channels.ListChannels(t.Context(), model.Page{Limit: 100})
		if err != nil || len(rows) != 1 {
			t.Fatalf("channels: %v %v", rows, err)
		}
		id := rows[0].ID
		accounts := WithChannelResolver(&testAccounts{user: auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin}}, channels)
		entries := ChannelEntries(accounts, channels, &Late[LocalAgents]{})
		registry, err := agenttool.NewRegistry(entries)
		if err != nil {
			t.Fatal(err)
		}
		ctx := WithAccess(t.Context(), Access{Management: true, Subject: auth.LocalAdmin, ExecutionID: "paused-backup"})
		call := func(name, fields string, out any) error {
			t.Helper()
			selected, err := registry.Resolve(name, name, "", "", nil)
			if err != nil {
				return err
			}
			raw, err := registry.Execute(ctx, selected, jsontext.Value(`{"channelID":"`+string(id)+`",`+fields+`}`), true, false)
			if err != nil {
				return err
			}
			return json.Unmarshal([]byte(raw), out)
		}
		var updated channelOutput
		if err := call("channel.manage", `"op":"update","backup":true`, &updated); err != nil {
			t.Fatal(err)
		}
		wait := func(ready func() bool) {
			t.Helper()
			timeout := time.NewTimer(3 * time.Second)
			defer timeout.Stop()
			ticker := time.NewTicker(time.Millisecond)
			defer ticker.Stop()
			for !ready() {
				select {
				case <-ticker.C:
				case <-timeout.C:
					t.Fatal("backup transition not ready")
				}
			}
		}
		wait(func() bool {
			progress, err := channels.MessageBackupProgress(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			return progress.Status == "ready" && progress.MessageCount == 1
		})
		if err := call("channel.manage", `"op":"update","backup":false`, &updated); err != nil || updated.MessageBackupEnabled {
			t.Fatalf("pause: %+v %v", updated, err)
		}
		var session sessionOutput
		if err := call("channel.sessions", `"sessionID":"new-session"`, &session); err != nil || session.ID != "new-session" || session.GroupID != "group" {
			t.Fatalf("online session: %+v %v", session, err)
		}
		if message, err := channels.GetMessage(ctx, id, "saved-session", "new-message"); err != nil || message.ID != "new-message" || message.Content != "retained content" {
			t.Fatalf("online message: %+v %v", message, err)
		}
		for _, tc := range []struct {
			status int
			want   error
		}{{404, errors.ErrNotFound}, {401, errors.ErrUnauthenticated}, {409, errors.ErrConflict}} {
			source.status.Store(int64(tc.status))
			if err := call("channel.sessions", `"sessionID":"saved-session"`, &session); !errors.Is(err, tc.want) || errors.Is(err, errors.ErrUnavailable) {
				t.Errorf("online session %d: %v", tc.status, err)
			}
			if _, err := channels.GetMessage(ctx, id, "saved-session", "saved-message"); !errors.Is(err, tc.want) || errors.Is(err, errors.ErrUnavailable) {
				t.Errorf("online message %d: %v", tc.status, err)
			}
		}
		source.status.Store(0)
		if err := wire.Close(); err != nil {
			t.Fatal(err)
		}
		wait(func() bool { return !channels.IsOnline(id) })
		unavailable := func(err error) {
			t.Helper()
			if !errors.Is(err, errors.ErrUnavailable) || errors.Is(err, errors.ErrNotFound) {
				t.Errorf("missing offline copy: %v; want unavailable, not not-found", err)
			}
		}
		unavailable(call("channel.sessions", `"sessionID":"new-session"`, &session))
		_, err = channels.GetMessage(ctx, id, "saved-session", "new-message")
		unavailable(err)
		session = sessionOutput{}
		if err := call("channel.sessions", `"sessionID":"saved-session"`, &session); err != nil || session.ID != "saved-session" || session.Name != "Retained" {
			t.Fatalf("backed up session: %+v %v", session, err)
		}
		if row, err := channels.GetSession(ctx, id, "saved-session"); err != nil || !row.FromBackup {
			t.Fatalf("session backup: %+v %v", row, err)
		}
		if message, err := channels.GetMessage(ctx, id, "saved-session", "saved-message"); err != nil || !message.FromBackup || message.Content != "retained content" {
			t.Fatalf("backed up message: %+v %v", message, err)
		}
		if thread, fromBackup, err := channels.GetSubsession(ctx, id, "saved-session", "saved-thread"); err != nil || !fromBackup || thread.Name != "Retained thread" {
			t.Fatalf("anchor copy: %+v %v %v", thread, fromBackup, err)
		}
		_, _, err = channels.GetSubsession(ctx, id, "saved-session", "new-thread")
		unavailable(err)
		ref, err := mediaref.Parse("media://" + string(base.NewFileID()))
		if err != nil {
			t.Fatal(err)
		}
		_, err = channels.GetFile(ctx, id, http.MethodGet, ref, nil)
		unavailable(err)
		if page, err := channels.ListMessages(ctx, id, model.MessageQuery{SessionID: "new-session"}); err != nil || !page.FromBackup || len(page.Items) != 0 {
			t.Fatalf("empty offline list: %+v %v", page, err)
		}
	})
}

func TestMessageReadBackupSourceWhileOnline(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		channels, err := channelservice.New(2, channelservice.ToolConfig{Timeout: time.Second}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := channels.Close(); err != nil {
				t.Error(err)
			}
		})
		if err := channels.StartBackups(t.Context(), t.TempDir(), nil); err != nil {
			t.Fatal(err)
		}
		source := &discoveryBackupSource{}
		channeltest.Connect(t, channels, source, nil)
		rows, err := channels.ListChannels(t.Context(), model.Page{Limit: 100})
		if err != nil || len(rows) != 1 {
			t.Fatalf("channels: %v %v", rows, err)
		}
		id := rows[0].ID
		accounts := WithChannelResolver(&testAccounts{user: auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin}}, channels)
		entries := append(ChannelEntries(accounts, channels, &Late[LocalAgents]{}), MessageEntries(accounts, channels)...)
		registry, err := agenttool.NewRegistry(entries)
		if err != nil {
			t.Fatal(err)
		}
		ctx := WithAccess(t.Context(), Access{Management: true, Subject: auth.LocalAdmin, ExecutionID: "online-backup-search"})

		manageTool, err := registry.Resolve("channel.manage", "channel.manage", "", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := registry.Execute(ctx, manageTool, jsontext.Value(`{"channelID":"`+string(id)+`","op":"update","backup":true}`), true, false); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			progress, err := channels.MessageBackupProgress(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if progress.Status == "ready" && progress.MessageCount == 1 {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if !channels.IsOnline(id) {
			t.Fatal("channel should remain online")
		}

		readTool, err := registry.Resolve("message.read", "message.read", "", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		compact := append(jsontext.Value(nil), readTool.InputSchema...)
		if err := compact.Compact(); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(compact), "$defs") {
			t.Fatalf("message.read schema must not contain $defs: %s", compact)
		}

		raw, err := registry.Execute(ctx, readTool, jsontext.Value(`{"channelID":"`+string(id)+`","sessionID":"saved-session","source":"backup","keyword":"retained"}`), true, false)
		if err != nil {
			t.Fatalf("message.read source=backup while online failed: %v", err)
		}
		var out messagePageTranscript
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatal(err)
		}
		if !out.FromBackup || out.Count != 1 || !strings.Contains(out.Transcript, "retained content") {
			t.Fatalf("unexpected online backup search transcript output: %+v", out)
		}

		rawJSON, err := registry.Execute(ctx, readTool, jsontext.Value(`{"channelID":"`+string(id)+`","sessionID":"saved-session","source":"backup","keyword":"retained","format":"json"}`), true, false)
		if err != nil {
			t.Fatalf("message.read source=backup format=json while online failed: %v", err)
		}
		var outJSON messagePage
		if err := json.Unmarshal([]byte(rawJSON), &outJSON); err != nil {
			t.Fatal(err)
		}
		if !outJSON.FromBackup || len(outJSON.Items) != 1 || outJSON.Items[0].Content != "retained content" {
			t.Fatalf("unexpected online backup search json output: %+v", outJSON)
		}

		if _, err := registry.Execute(ctx, readTool, jsontext.Value(`{"channelID":"`+string(id)+`","sessionID":"saved-session","source":"live"}`), true, false); err == nil {
			t.Fatal("expected invalid source=live to fail")
		}
	})
}
