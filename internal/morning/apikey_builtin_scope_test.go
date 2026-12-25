package morning

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	morninghttp "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

// TestMorningChatBoundary replaces the retired explicit-key exception with independent administrator-only storage and APIs.
func TestMorningChatBoundary(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		app := startAssembledApp(t, connection)
		store := db.New(app.database)
		server := httptest.NewServer(app.http.Handler())
		defer server.Close()
		decode := func(raw []byte, out any) {
			t.Helper()
			if err := json.Unmarshal(raw, out); err != nil {
				t.Fatal(err)
			}
		}
		const admin = "test-admin-key"
		var listed morninghttp.ChannelsResp
		decode(apiCall(t, server.URL, admin, "GET", "/api/v1/channels", "", 200), &listed)
		if len(listed.Items) != 0 {
			t.Errorf("fresh instance created Channels: %+v", listed)
		}
		var count int64
		if err := app.database.Read().Model(&model.Channel{}).Where("type = ?", "morning").Count(&count).Error; err != nil || count != 0 {
			t.Errorf("chat is still a Channel: %d %v", count, err)
		}
		for _, entity := range []any{&model.ChatSession{}, &model.ChatMessage{}, &model.Submessage{}} {
			if app.database.Read().Migrator().HasColumn(entity, "channel_id") {
				t.Fatalf("chat storage retains Channel identity: %T", entity)
			}
		}
		registration, err := app.channels.Register(t.Context(), "", true, model.Channel{ChannelType: "scope", AccountID: "external", Finger: "synthetic-device"})
		if err != nil {
			t.Fatal(err)
		}
		_ = registration
		channels, err := app.channels.ListChannels(t.Context(), model.Page{})
		if err != nil || len(channels) != 1 {
			t.Fatal(channels, err)
		}
		external := channels[0]
		for _, local := range []bool{false, true} {
			if _, err := app.channels.Register(t.Context(), "Bearer "+admin, local, model.Channel{ChannelType: "morning", AccountID: "forged", Finger: "synthetic-device"}); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("reserved registration local=%v: %v", local, err)
			}
		}
		var session morninghttp.ChatSessionResp
		decode(apiCall(t, server.URL, admin, "POST", "/api/v1/chat/sessions", `{"name":"Private conversation"}`, 200), &session)
		message := model.ChatMessage{ID: string(base.NewBuiltinMessageID()), SessionID: session.ID, Type: "text", Content: "private-chat-content"}
		if err := store.AppendChatMessage(t.Context(), message); err != nil {
			t.Fatal(err)
		}
		block := model.Submessage{ID: "entry.0", SessionID: session.ID, MessageID: message.ID, Type: "text", Status: "succeeded", Content: "private-block"}
		if err := store.SaveSubmessage(t.Context(), block); err != nil {
			t.Fatal(err)
		}
		root := "/api/v1/chat"
		paths := []struct{ method, path, body string }{
			{"GET", root + "/config", ""}, {"PUT", root + "/config", `{"maxSteps":4}`},
			{"GET", root + "/sessions", ""}, {"POST", root + "/sessions", `{"name":"blocked"}`},
			{"GET", root + "/sessions/" + session.ID, ""},
			{"GET", root + "/sessions/" + session.ID + "/messages", ""},
			{"GET", root + "/sessions/" + session.ID + "/messages/" + message.ID, ""},
			{"GET", root + "/sessions/" + session.ID + "/messages/" + message.ID + "/submessages", ""},
			{"GET", root + "/sessions/" + session.ID + "/messages/" + message.ID + "/submessages/entry.0", ""},
			{"POST", root + "/sessions/" + session.ID + "/cancel", ""},
			{"POST", root + "/messages", fmt.Sprintf(`{"sessionID":%q,"contents":[{"type":"text","content":"blocked"}]}`, session.ID)},
			{"POST", root + "/messages", fmt.Sprintf(`{"sessionID":%q,"stream":true,"contents":[{"type":"text","content":"blocked"}]}`, session.ID)},
		}
		for _, req := range paths[:10] {
			apiCall(t, server.URL, admin, req.method, req.path, req.body, 200)
		}
		cookies := chatAdminCookies(t, server, admin)
		for _, req := range paths[:10] {
			chatCookieCall(t, server, cookies, req.method, req.path, req.body)
		}

		apiCall(t, server.URL, admin, "GET", "/api/v1/channels/"+string(external.ID)+"/sessions/"+session.ID+"/messages/"+message.ID, "", 503)
		// Read physical rows so a hidden Channel cannot escape the explicit-grant check.
		var physical []model.Channel
		if err := app.database.Read().Find(&physical).Error; err != nil {
			t.Fatal(err)
		}
		for _, row := range physical {
			var scoped morninghttp.APIKeyResp
			decode(apiCall(t, server.URL, admin, "POST", "/api/v1/apikeys", fmt.Sprintf(`{"name":"direct-scope","channelPermissions":[{"channelID":%q,"readOnly":false}]}`, row.ID), 201), &scoped)
			for _, suffix := range []string{"/sessions", "/sessions/" + session.ID, "/sessions/" + session.ID + "/messages"} {
				apiCall(t, server.URL, scoped.Key, "GET", "/api/v1/channels/"+string(row.ID)+suffix, "", 503)
			}
		}
		keys := []morninghttp.APIKeyResp{}
		for _, body := range []string{`{"name":"all","allChannels":true}`, fmt.Sprintf(`{"name":"explicit","channelPermissions":[{"channelID":%q,"readOnly":false}]}`, external.ID), `{"name":"none"}`} {
			var key morninghttp.APIKeyResp
			decode(apiCall(t, server.URL, admin, "POST", "/api/v1/apikeys", body, 201), &key)
			keys = append(keys, key)
			for _, req := range paths {
				apiCall(t, server.URL, key.Key, req.method, req.path, req.body, 403)
			}
			apiCall(t, server.URL, key.Key, "POST", "/api/v1/login", fmt.Sprintf(`{"key":%q}`, key.Key), 200)
		}
		apiCall(t, server.URL, admin, "POST", "/api/v1/runs", fmt.Sprintf(`{"scope":{"channelID":"","sessionID":%q}}`, session.ID), 405)
		provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: "+`{"type":"response.completed","response":{"id":"cookie","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"cookie reply"}]}]}}`+"\n\n")
		}))
		defer provider.Close()
		apiCall(t, server.URL, admin, "POST", "/api/v1/modelproviders", fmt.Sprintf(`{"id":"cookie","preset":"custom-responses","baseURL":%q,"models":[{"modelID":"test","kind":"llm","contextWindow":65536,"streaming":true}]}`, provider.URL), 200)
		chatCookieCall(t, server, cookies, "PUT", root+"/config", `{"modelID":"cookie/test"}`)
		var sent morninghttp.ChatSendResp
		decode(chatCookieCall(t, server, cookies, "POST", root+"/messages", `{"contents":[{"type":"text","content":"cookie input"}]}`), &sent)
		if sent.Data == nil || len(sent.Messages) != 1 {
			t.Fatal("cookie JSON send lost its receipt", sent)
		}
		if err := app.chat.Wait(t.Context(), base.AgentSessionID(sent.Data.AgentSessionID), base.AgentEntryID(sent.Data.InputEntryID)); err != nil {
			t.Fatal(err)
		}
		history := chatCookieCall(t, server, cookies, "GET", root+"/sessions/"+sent.Data.SessionID+"/messages", "")
		if !strings.Contains(string(history), "cookie reply") {
			t.Fatalf("cookie history lost reply: %s", history)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		open := func(key string) *websocket.Conn {
			t.Helper()
			conn, resp, err := websocket.Dial(ctx, server.URL+"/api/v1/events", &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + key}}})
			if err != nil {
				if resp != nil {
					resp.Body.Close()
				}
				t.Fatal(err)
			}
			t.Cleanup(func() { conn.CloseNow() })
			return conn
		}
		adminStream := open(admin)
		streams := []*websocket.Conn{}
		for _, key := range keys[:2] {
			streams = append(streams, open(key.Key))
		}
		if _, err := app.events.Publish(ctx, event.Event{ChatSessionID: session.ID, Type: "message.created", Data: jsontext.Value(fmt.Sprintf(`{"sessionID":%q,"content":"private-chat-event"}`, session.ID))}); err != nil {
			t.Fatal(err)
		}
		_, raw, err := adminStream.Read(ctx)
		if err != nil || !strings.Contains(string(raw), "private-chat-event") || !strings.Contains(string(raw), "/chat/sessions/"+session.ID) {
			t.Fatalf("administrator event: %s %v", raw, err)
		}
		if _, err := app.events.Publish(ctx, event.Event{ChannelID: string(external.ID), Type: "message.created", Data: jsontext.Value(`{"id":"source-message","sessionID":"source","type":"text","content":"allowed-channel-event"}`)}); err != nil {
			t.Fatal(err)
		}
		for _, conn := range streams[:2] {
			_, raw, err := conn.Read(ctx)
			if err != nil || !strings.Contains(string(raw), "allowed-channel-event") || strings.Contains(string(raw), "private-chat-event") {
				t.Fatalf("key event leaked chat or missed Channel: %s %v", raw, err)
			}
		}
		apiCall(t, server.URL, keys[2].Key, "GET", "/api/v1/events", "", 403)
		if _, err := app.chat.CreateSession(t.Context(), keys[0].ID, "forbidden"); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("domain accepted API key: %v", err)
		}
		if _, err := app.chat.CreateSession(t.Context(), auth.LocalAdmin, "administrator"); err != nil {
			t.Fatal(err)
		}
	})
}

func chatAdminCookies(t *testing.T, server *httptest.Server, key string) []*http.Cookie {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), "POST", server.URL+"/api/v1/login", strings.NewReader(fmt.Sprintf(`{"key":%q}`, key)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || len(resp.Cookies()) == 0 {
		t.Fatalf("administrator login: %s", resp.Status)
	}
	return resp.Cookies()
}

func chatCookieCall(t *testing.T, server *httptest.Server, cookies []*http.Cookie, method, path, body string) jsontext.Value {
	t.Helper()
	return cookieCallStatus(t, server, cookies, method, path, body, 200)
}

func cookieCallStatus(t *testing.T, server *httptest.Server, cookies []*http.Cookie, method, path, body string, status int) jsontext.Value {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for _, cookie := range cookies {
		req.AddCookie(cookie)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", server.URL)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var envelope struct {
		Code string         `json:"code"`
		Data jsontext.Value `json:"data"`
	}
	if err := json.UnmarshalRead(resp.Body, &envelope); err != nil || resp.StatusCode != status || (envelope.Code == "ok") != (status == 200) {
		t.Fatalf("cookie %s %s: status=%d code=%q err=%v", method, path, resp.StatusCode, envelope.Code, err)
	}
	return envelope.Data
}
