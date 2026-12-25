package http

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
)

// Only the external source is a fixture; HTTP handlers, tunnel, services and backup reads are real.
type nestedThreadSource struct {
	messages []channelclient.MessageResp
	threads  []channelclient.SubsessionResp
}

func (nestedThreadSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "mock", AccountID: "nested-http", SelfID: "self"}, nil
}

func (s nestedThreadSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, args := channeltest.Call(r)
	var data any
	switch name {
	case channelclient.ToolSessionList:
		data = channelclient.SessionPage{Items: []channelclient.SessionResp{}}
	case channelclient.ToolMessageList:
		items := []channelclient.MessageResp{}
		for _, message := range s.messages {
			if message.SessionID == args.Get("sessionID") && message.SubsessionID == args.Get("subsessionID") {
				items = append(items, message)
			}
		}
		data = channelclient.MessagePage{Items: items}
	case channelclient.ToolMessageGet:
		for _, message := range s.messages {
			if message.SessionID == args.Get("sessionID") && message.ID == args.Get("messageID") {
				data = message
				break
			}
		}
	case channelclient.ToolSubsessionGet:
		for _, thread := range s.threads {
			if thread.SessionID == args.Get("sessionID") && thread.ID == args.Get("subsessionID") {
				data = thread
				break
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	code := "ok"
	if data == nil {
		code = "common.not_found"
		w.WriteHeader(http.StatusNotFound)
	}
	if err := json.MarshalWrite(w, struct {
		Code string `json:"code"`
		Data any    `json:"data"`
	}{Code: code, Data: data}); err != nil {
		panic(err)
	}
}

func TestNestedSubsessionHTTPNavigation(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		channels, err := channelservice.New(4, channelservice.ToolConfig{Timeout: 2 * time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		home := t.TempDir()
		t.Cleanup(func() { channels.Close() })
		if err := channels.StartBackups(ctx, home, nil); err != nil {
			t.Fatal(err)
		}
		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "test_session"}, "", auth.Verifiers{Bearer: func(context.Context, string) (*auth.Principal, error) {
			return &auth.Principal{Kind: auth.LocalAdmin, Subject: "usr_test"}, nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		service := &Service{channels: channels}
		router := gin.New()
		service.initMessageRouter(router.Group("/api/v1/channels/:channelID", authentication.Middleware(), toolCaller))
		router.POST("/api/channel/events", service.channelSession, service.handleReportEvent)
		channels.SetHandler(router)
		at := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
		source := nestedThreadSource{
			messages: []channelclient.MessageResp{
				{ID: "root-anchor", SessionID: "room", Type: "text", Content: "Root message", Time: at, Subsessions: []channelclient.SubsessionSummary{{ID: "child", Name: "Child", ReplyCount: 1, LastReplyTime: at.Add(time.Second)}}},
				{ID: "child-anchor", SessionID: "room", SubsessionID: "child", Type: "text", Content: "Child message", Time: at.Add(time.Second), Subsessions: []channelclient.SubsessionSummary{{ID: "grandchild", Name: "Grandchild", ReplyCount: 1, LastReplyTime: at.Add(2 * time.Second)}}},
				{ID: "leaf", SessionID: "room", SubsessionID: "grandchild", Type: "text", Content: "Grandchild message", Time: at.Add(2 * time.Second)},
			},
			threads: []channelclient.SubsessionResp{
				{ID: "child", SessionID: "room", AnchorMessageID: "root-anchor", Name: "Child", ReplyCount: 2, LastReplyTime: at.Add(time.Second), Content: "Child snapshot"},
				{ID: "grandchild", SessionID: "room", AnchorMessageID: "child-anchor", Name: "Grandchild", ReplyCount: 3, LastReplyTime: at.Add(2 * time.Second), Content: "Grandchild snapshot"},
			},
		}
		var id base.ChannelID
		wire := channeltest.Connect(t, channels, source, func(_ context.Context, ch model.Channel) (model.Channel, error) { id = ch.ID; return ch, nil })
		if _, err := channels.UpdateMessageBackup(ctx, id, true); err != nil {
			t.Fatal(err)
		}
		events := EventsReq{}
		for _, message := range source.messages {
			raw, err := json.Marshal(message)
			if err != nil {
				t.Fatal(err)
			}
			events.Events = append(events.Events, base.ChannelEvent{Type: "message.created", Data: raw})
		}
		body, err := json.Marshal(events)
		if err != nil {
			t.Fatal(err)
		}
		request, err := http.NewRequestWithContext(ctx, "POST", "http://morning.internal/api/channel/events", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		client := &http.Client{Transport: wire.Transport(), Timeout: 2 * time.Second}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		var reported SuccessResp[EventsResp]
		err = json.UnmarshalRead(response.Body, &reported)
		closeErr := response.Body.Close()
		if err != nil || closeErr != nil || response.StatusCode != http.StatusOK || reported.Code != "ok" || len(reported.Data.Events) != 3 {
			t.Fatalf("report messages = %+v, status=%d, decode=%v, close=%v", reported, response.StatusCode, err, closeErr)
		}
		for _, result := range reported.Data.Events {
			if result.Notification != "accepted" {
				t.Fatalf("message backup admission = %+v", result)
			}
		}
		cfg := database.DefaultConfig(database.SQLite)
		cfg.SQLite.Path = filepath.Join(home, "backup", string(id), "db", "backup.db")
		backup, err := database.Open(ctx, cfg, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := backup.Close(); err != nil {
				t.Error(err)
			}
		})
		waitFor := func(name string, ready func() bool) {
			t.Helper()
			timer := time.NewTimer(5 * time.Second)
			defer timer.Stop()
			ticker := time.NewTicker(10 * time.Millisecond)
			defer ticker.Stop()
			for !ready() {
				select {
				case <-timer.C:
					t.Fatalf("timed out waiting for %s", name)
				case <-ticker.C:
				}
			}
		}
		waitFor("message event backup", func() bool {
			message, err := db.New(backup).Message(ctx, id, "room", "leaf")
			return err == nil && message.Content == "Grandchild message"
		})
		basePath := "/api/v1/channels/" + string(id) + "/sessions/room"
		read := func(t *testing.T, path, wantSource string, out any) {
			t.Helper()
			r := httptest.NewRequest("GET", basePath+path, nil)
			r.Header.Set("Authorization", "Bearer test-token")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			var envelope struct {
				Code string         `json:"code"`
				Data jsontext.Value `json:"data"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
				t.Fatal(err)
			}
			if w.Code != http.StatusOK || envelope.Code != "ok" || w.Header().Get("X-Morning-Source") != wantSource {
				t.Fatalf("GET %s = %d %s, source=%q, want %q", path, w.Code, w.Body, w.Header().Get("X-Morning-Source"), wantSource)
			}
			if err := json.Unmarshal(envelope.Data, out); err != nil {
				t.Fatal(err)
			}
		}
		navigate := func(t *testing.T, from string, fallback bool) {
			readPage := func(threadID, messageID, content, childID string) MessageResp {
				t.Helper()
				path := "/messages"
				if threadID != "" {
					path += "?subsessionID=" + url.QueryEscape(threadID)
				}
				var page MessagesResp
				read(t, path, from, &page)
				if page.ChannelID != string(id) || len(page.Items) != 1 {
					t.Fatalf("thread %q page = %+v", threadID, page)
				}
				message := page.Items[0]
				if message.ID != messageID || message.Content != content || message.SubsessionID != threadID || message.SessionID != "room" || message.ChannelID != string(id) {
					t.Fatalf("thread %q message = %+v", threadID, message)
				}
				if childID == "" && len(message.Subsessions) != 0 || childID != "" && (len(message.Subsessions) != 1 || message.Subsessions[0].ID != childID) {
					t.Fatalf("thread %q children = %+v, want %q", threadID, message.Subsessions, childID)
				}
				return message
			}
			readThread := func(threadID, anchorID, name, content string, replies int) SubsessionResp {
				t.Helper()
				var thread SubsessionResp
				read(t, "/subsessions/"+url.PathEscape(threadID), from, &thread)
				if fallback {
					content, replies = "", 1
				}
				if thread.ID != threadID || thread.SessionID != "room" || thread.AnchorMessageID != anchorID || thread.Name != name || thread.Content != content || thread.ReplyCount != replies {
					t.Fatalf("thread %q = %+v, want anchor=%s name=%s content=%q replies=%d", threadID, thread, anchorID, name, content, replies)
				}
				return thread
			}
			root := readPage("", "root-anchor", "Root message", "child")
			child := readThread(root.Subsessions[0].ID, root.ID, "Child", "Child snapshot", 2)
			childMessage := readPage(child.ID, "child-anchor", "Child message", "grandchild")
			grandchild := readThread(childMessage.Subsessions[0].ID, childMessage.ID, "Grandchild", "Grandchild snapshot", 3)
			readPage(grandchild.ID, "leaf", "Grandchild message", "")
			// Navigate using returned anchors and owners, not hard-coded parent URLs.
			var parentAnchor MessageResp
			read(t, "/messages/"+url.PathEscape(grandchild.AnchorMessageID), from, &parentAnchor)
			if parentAnchor.ID != childMessage.ID || parentAnchor.SubsessionID != child.ID || parentAnchor.Content != "Child message" {
				t.Fatalf("grandchild parent anchor = %+v", parentAnchor)
			}
			parent := readThread(parentAnchor.SubsessionID, root.ID, "Child", "Child snapshot", 2)
			readPage(parent.ID, "child-anchor", "Child message", "grandchild")
			var rootAnchor MessageResp
			read(t, "/messages/"+url.PathEscape(parent.AnchorMessageID), from, &rootAnchor)
			if rootAnchor.ID != root.ID || rootAnchor.SubsessionID != "" || rootAnchor.Content != "Root message" {
				t.Fatalf("child parent anchor = %+v", rootAnchor)
			}
			readPage(rootAnchor.SubsessionID, "root-anchor", "Root message", "child")
		}
		if !t.Run("online", func(t *testing.T) { navigate(t, "", false) }) {
			return
		}
		if err := wire.Close(); err != nil {
			t.Fatal(err)
		}
		waitFor("source disconnect", func() bool { return !channels.IsOnline(id) })
		if !t.Run("offline_snapshot", func(t *testing.T) { navigate(t, "backup", false) }) {
			return
		}
		if err := backup.Write().Where("channel_id = ?", id).Delete(&model.Subsession{}).Error; err != nil {
			t.Fatal(err)
		}
		t.Run("offline_anchor_fallback", func(t *testing.T) { navigate(t, "backup", true) })
	})
}
