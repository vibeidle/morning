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

	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	morninghttp "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

type scopedSource struct{ account string }

func (scopedSource) ToolNames() []string {
	return []string{channelclient.ToolMessageSend, channelclient.ToolContactGet, channelclient.ToolGroupGet, channelclient.ToolSessionList, channelclient.ToolSessionGet, channelclient.ToolMessageList, channelclient.ToolMessageGet, channelclient.ToolSubsessionGet, channelclient.ToolSyncPull, channelclient.ToolSessionCancel}
}

func (s scopedSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "scope", AccountID: s.account}, nil
}
func (s scopedSource) SendMessage(_ context.Context, in channelclient.SendReq) (channelclient.SendResp, error) {
	return channelclient.SendResp{Messages: []channelclient.MessageResp{{ID: "sent", SessionID: in.SessionID, Type: "text", Content: in.Contents[0].Content}}}, nil
}
func (s scopedSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, _ := channeltest.Call(r)
	var data any
	switch name {
	case channelclient.ToolSessionCancel:
		data = channelclient.CancelSessionResp{Canceled: true}
	case channelclient.ToolSessionList:
		data = channelclient.SessionPage{Items: []channelclient.SessionResp{{ID: "session", Content: s.account}}}
	case channelclient.ToolMessageList:
		data = channelclient.MessagePage{Items: []channelclient.MessageResp{{ID: "message", SessionID: "session", Type: "text", Content: s.account}}}
	default:
		w.WriteHeader(404)
		return
	}
	raw, err := json.Marshal(map[string]any{"code": "ok", "data": data})
	if err != nil {
		panic(err)
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(raw)
}

// TestAPIKeyChannelScopes follows the Issue's C1/C2 read, write, register and future-Channel paths on both stores.
// A permitted marker follows the forbidden events so an idle stream cannot pass the filter check.
func TestAPIKeyChannelScopes(t *testing.T) {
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
		channeltest.Connect(t, app.channels, scopedSource{"C1"}, nil)
		channeltest.Connect(t, app.channels, scopedSource{"C2"}, nil)
		channels, err := app.channels.ListChannels(t.Context(), model.Page{})
		if err != nil {
			t.Fatal(err)
		}
		var c1, c2 string
		for _, c := range channels {
			if c.AccountID == "C1" {
				c1 = string(c.ID)
			}
			if c.AccountID == "C2" {
				c2 = string(c.ID)
			}
		}
		if c1 == "" || c2 == "" {
			t.Fatal("missing synthetic channels")
		}
		create := func(body string) morninghttp.APIKeyResp {
			t.Helper()
			var key morninghttp.APIKeyResp
			decode(apiCall(t, server.URL, "test-admin-key", "POST", "/api/v1/apikeys", body, 201), &key)
			return key
		}
		key := create(fmt.Sprintf(`{"name":"C1 reader","channelPermissions":[{"channelID":%q,"readOnly":true}]}`, c1))
		root := "/api/v1/channels/" + c1
		for _, query := range []string{"?limit=1", "?limit=1&before=END"} {
			var list morninghttp.ChannelsResp
			raw := apiCall(t, server.URL, key.Key, "GET", "/api/v1/channels"+query, "", 200)
			decode(raw, &list)
			if len(list.Items) != 1 || list.Items[0].ID != c1 || strings.Contains(string(raw), c2) {
				t.Fatalf("scope leaked through pagination: %s", raw)
			}
		}
		raw := apiCall(t, server.URL, key.Key, "GET", root+"/sessions", "", 200)
		if !strings.Contains(string(raw), "C1") || strings.Contains(string(raw), "C2") {
			t.Fatalf("session scope: %s", raw)
		}
		if data := apiCall(t, server.URL, key.Key, "GET", root+"/sessions/session/messages", "", 200); !strings.Contains(string(data), "C1") {
			t.Fatalf("read-only message history: %s", data)
		}
		for _, suffix := range []string{"", "/sessions", "/sessions/session/messages", "/contacts", "/tools", "/tasks"} {
			apiCall(t, server.URL, key.Key, "GET", "/api/v1/channels/"+c2+suffix, "", 403)
		}
		var specs morninghttp.ChannelToolSpecsResp
		decode(apiCall(t, server.URL, key.Key, "GET", root+"/tools", "", 200), &specs)
		if len(specs.Items) == 0 {
			t.Fatal("reader sees no read-only tools")
		}
		for _, tool := range specs.Items {
			if !tool.ReadOnly || tool.Name == "message.send" {
				t.Fatalf("reader sees write tool: %+v", tool)
			}
		}
		var search morninghttp.ChannelToolsResp
		decode(apiCall(t, server.URL, key.Key, "GET", "/api/v1/channeltools", "", 200), &search)
		if len(search.Items) == 0 {
			t.Fatal("reader search is empty")
		}
		for _, tool := range search.Items {
			if !tool.ReadOnly || tool.ChannelID != c1 {
				t.Fatalf("search leaked tool: %+v", tool)
			}
		}
		readCall := apiCall(t, server.URL, key.Key, "POST", root+"/call", `{"name":"message.list","arguments":{"sessionID":"session"}}`, 200)
		if !strings.Contains(string(readCall), "C1") {
			t.Fatalf("read-only call: %s", readCall)
		}
		var logged []model.ToolCall
		for _, id := range []string{c1, c2} {
			row := model.ToolCall{ID: base.NewToolCallID(), ChannelID: base.ChannelID(id), Name: "synthetic", Status: "succeeded", Arguments: `{}`, Result: `{}`}
			if err := store.InsertToolCall(t.Context(), &row); err != nil {
				t.Fatal(err)
			}
			logged = append(logged, row)
		}
		raw = apiCall(t, server.URL, "test-admin-key", "GET", "/api/v1/toolcalls/"+string(logged[0].ID), "", 200)
		if !strings.Contains(string(raw), string(logged[0].ID)) {
			t.Fatalf("administrator audit: %s", raw)
		}
		apiCall(t, server.URL, key.Key, "GET", "/api/v1/toolcalls?limit=1&before=END", "", 403)
		apiCall(t, server.URL, key.Key, "GET", "/api/v1/toolcalls/"+string(logged[0].ID), "", 403)
		apiCall(t, server.URL, key.Key, "GET", "/api/v1/toolcalls/"+string(logged[1].ID), "", 403)

		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		stream, _, err := websocket.Dial(ctx, server.URL+"/api/v1/events", &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": []string{"Bearer " + key.Key}}})
		if err != nil {
			t.Fatal(err)
		}
		defer stream.CloseNow()
		publish := func(id, marker string) {
			t.Helper()
			if _, err := app.events.Publish(ctx, event.Event{ChannelID: id, Type: "scope.marker", Data: jsontext.Value(fmt.Sprintf(`{"marker":%q}`, marker))}); err != nil {
				t.Fatal(err)
			}
		}
		readMarker := func(want string) {
			t.Helper()
			for {
				_, raw, err := stream.Read(ctx)
				if err != nil {
					t.Fatalf("event scope: %s, %v; want %s", raw, err, want)
				}
				if !strings.Contains(string(raw), `"type":"scope.marker"`) {
					continue
				}
				if !strings.Contains(string(raw), want) {
					t.Fatalf("event scope: %s; want %s", raw, want)
				}
				return
			}
		}
		publish(c2, "forbidden-C2")
		publish("", "forbidden-global")
		publish(c1, "allowed-C1")
		readMarker("allowed-C1")

		send := `{"sessionID":"session","contents":[{"type":"text","content":"scope send"}]}`
		tool := `{"name":"message.send","arguments":{"sessionID":"session","contents":[{"type":"text","content":"tool send"}]}}`
		before, err := store.ToolCalls(t.Context(), model.ToolCallFilter{}, model.Page{})
		if err != nil {
			t.Fatal(err)
		}
		apiCall(t, server.URL, key.Key, "POST", root+"/messages", send, 403)
		apiCall(t, server.URL, key.Key, "POST", root+"/call", tool, 403)
		apiCall(t, server.URL, key.Key, "POST", root+"/sessions/session/cancel", "", 403)
		after, err := store.ToolCalls(t.Context(), model.ToolCallFilter{}, model.Page{})
		if err != nil || len(after) != len(before) {
			t.Fatal("denied write created call", err)
		}
		outbox, _, err := store.ListOutbox(t.Context(), model.OutboxFilter{})
		if err != nil || len(outbox) != 0 {
			t.Fatal("denied write created outbox", err)
		}
		apiCall(t, server.URL, "test-admin-key", "PUT", "/api/v1/apikeys/"+key.ID, fmt.Sprintf(`{"channelPermissions":[{"channelID":%q}]}`, c1), 200)
		apiCall(t, server.URL, key.Key, "POST", root+"/messages", send, 200)
		if data := apiCall(t, server.URL, key.Key, "POST", root+"/sessions/session/cancel", "", 200); !strings.Contains(string(data), `"canceled":true`) {
			t.Fatalf("source cancellation: %s", data)
		}
		apiCall(t, server.URL, key.Key, "POST", root+"/call", tool, 200)
		apiCall(t, server.URL, key.Key, "POST", "/api/v1/channels/"+c2+"/call", tool, 403)
		apiCall(t, server.URL, key.Key, "GET", root+"/messages?sessionID=session", "", 200)
		apiCall(t, server.URL, key.Key, "POST", root+"/call", `{"name":"channel.info","arguments":{}}`, 200)
		for _, path := range []string{"/api/v1/automations", "/api/v1/models", "/api/v1/files", "/api/v1/outbox", "/api/v1/local-agents", "/api/v1/apikeys", "/api/v1/system-settings", "/api/v1/lan-sharing", "/api/v1/storages", "/api/v1/storage-settings"} {
			apiCall(t, server.URL, key.Key, "GET", path, "", 403)
		}
		if err := store.SaveContact(t.Context(), model.Contact{ChannelID: base.ChannelID(c1), ID: "u1", Name: "C1 Contact", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		c1ContactURI := fmt.Sprintf("morning://channels/%s/contacts/u1", c1)
		c2ContactURI := fmt.Sprintf("morning://channels/%s/contacts/u1", c2)
		apiCall(t, server.URL, "test-admin-key", "POST", "/api/v1/identities/annotate", fmt.Sprintf(`{"uri":%q,"note":"admin-secret-note"}`, c1ContactURI), 200)
		apiCall(t, server.URL, key.Key, "GET", "/api/v1/identities/detail?uri="+c2ContactURI, "", 404)
		detailNonAdmin := apiCall(t, server.URL, key.Key, "GET", "/api/v1/identities/detail?uri="+c1ContactURI, "", 200)
		if strings.Contains(string(detailNonAdmin), "admin-secret-note") || strings.Contains(string(detailNonAdmin), `"note"`) {
			t.Fatalf("non-admin identity detail leaked admin note: %s", detailNonAdmin)
		}
		detailAdmin := apiCall(t, server.URL, "test-admin-key", "GET", "/api/v1/identities/detail?uri="+c1ContactURI, "", 200)
		if !strings.Contains(string(detailAdmin), "admin-secret-note") {
			t.Fatalf("admin identity detail missing note: %s", detailAdmin)
		}
		apiCall(t, server.URL, key.Key, "POST", "/api/v1/identities/annotate", fmt.Sprintf(`{"uri":%q,"note":"denied"}`, c1ContactURI), 403)
		for _, write := range []struct{ method, path, body string }{
			{"PUT", "/api/v1/local-agents/claude", `{"enabled":false}`},
			{"PUT", "/api/v1/system-settings", `{}`},
			{"PUT", "/api/v1/lan-sharing", `{"enabled":false}`},
			{"POST", "/api/v1/storages", `{}`},
			{"PUT", "/api/v1/storage-settings", `{}`},
			{"POST", "/api/v1/apikeys", `{"name":"denied"}`},
			{"PUT", "/api/v1/apikeys/" + key.ID, `{"name":"denied"}`},
			{"DELETE", "/api/v1/apikeys/" + key.ID, ""},
		} {
			apiCall(t, server.URL, key.Key, write.method, write.path, write.body, 403)
		}
		for _, path := range []string{"/api/v1/system-settings", "/api/v1/lan-sharing", "/api/v1/storages", "/api/v1/storage-settings", "/api/v1/apikeys"} {
			apiCall(t, server.URL, "test-admin-key", "GET", path, "", 200)
		}
		apiCall(t, server.URL, "test-admin-key", "GET", strings.Join([]string{"", "api", "admin", "v1", "settings"}, "/"), "", 404)
		none := create(`{"name":"no tools"}`)
		upload := func(raw string, want int) string {
			t.Helper()
			req := httptest.NewRequest("POST", "/api/v1/fileaction/upload", strings.NewReader("synthetic upload"))
			req.Header.Set("Authorization", "Bearer "+raw)
			req.Header.Set("X-File-Name", "fixture.txt")
			req.Header.Set("Content-Type", "application/octet-stream")
			response := httptest.NewRecorder()
			app.http.Handler().ServeHTTP(response, req)
			if response.Code != want {
				t.Fatalf("upload: %d want %d: %s", response.Code, want, response.Body)
			}
			if want == 200 {
				var result struct {
					Data morninghttp.FileResp `json:"data"`
				}
				decode(response.Body.Bytes(), &result)
				if !strings.HasPrefix(result.Data.Ref, "media://file_") {
					t.Fatal("missing attachment reference")
				}
				return result.Data.Ref
			}
			return ""
		}
		upload(none.Key, 403)
		attachment := upload(key.Key, 200)
		data := apiCall(t, server.URL, key.Key, "POST", root+"/messages", fmt.Sprintf(`{"sessionID":"session","contents":[{"type":"file","content":%q}]}`, attachment), 200)
		if !strings.Contains(string(data), attachment) {
			t.Fatal("source did not receive uploaded attachment")
		}
		upload("test-admin-key", 200)
		apiCall(t, server.URL, "test-admin-key", "PUT", "/api/v1/apikeys/"+key.ID, fmt.Sprintf(`{"channelPermissions":[{"channelID":%q}]}`, c2), 200)
		publish(c1, "revoked-C1")
		publish(c2, "allowed-C2")
		readMarker("allowed-C2")
		envKey, err := app.keys.GetByKey(t.Context(), "test-admin-key")
		if err != nil {
			t.Fatal(err)
		}
		for _, request := range []struct{ method, path, body string }{
			{"PUT", "/api/v1/apikeys/" + string(envKey.ID), `{"name":"changed"}`},
			{"DELETE", "/api/v1/apikeys/" + string(envKey.ID), ""},
			{"PUT", "/api/v1/apikeys/" + string(envKey.ID) + "/key", `{}`},
		} {
			apiCall(t, server.URL, "test-admin-key", request.method, request.path, request.body, 409)
		}
		apiCall(t, server.URL, "test-admin-key", "POST", "/api/v1/apikeys", `{"admin":true,"allChannels":true}`, 400)
		all := create(`{"name":"all reader","allChannels":true}`)
		for _, body := range []string{`{"name":"search","args":{}}`, `{"name":"unknown-tool","args":{}}`, `{"name":4}`, `{`} {
			apiCall(t, server.URL, all.Key, "POST", "/api/v1/call", body, 403)
		}
		apiCall(t, server.URL, "", "POST", "/api/v1/call", `{`, 401)
		for _, request := range []struct{ method, path string }{
			{"GET", "/api/v1/views/plugin/fixture/main/" + strings.Repeat("0", 64)}, {"POST", "/api/v1/views/plugin/fixture/call"},
			{"GET", "/api/v1/views/kv?scope=admin"},
		} {
			apiCall(t, server.URL, all.Key, request.method, request.path, "", 403)
		}
		for _, path := range []string{"/api/v1/system-settings", "/api/v1/lan-sharing", "/api/v1/storages", "/api/v1/storage-settings", "/api/v1/chat/sessions", "/api/v1/apikeys"} {
			apiCall(t, server.URL, all.Key, "GET", path, "", 403)
		}
		registrarRaw := apiCall(t, server.URL, "test-admin-key", "POST", "/api/v1/apikeys", `{"name":"collector","channelAccess":true,"morningAccess":true}`, 201)
		if !strings.Contains(string(registrarRaw), `"channelAccess":true`) || !strings.Contains(string(registrarRaw), `"morningAccess":true`) {
			t.Fatalf("expected camelCase access fields in APIKey response: %s", registrarRaw)
		}
		var registrar morninghttp.APIKeyResp
		decode(registrarRaw, &registrar)
		meRaw := apiCall(t, server.URL, registrar.Key, "GET", "/api/v1/me", "", 200)
		if !strings.Contains(string(meRaw), `"channelAccess":true`) || !strings.Contains(string(meRaw), `"morningAccess":true`) {
			t.Fatalf("expected camelCase access fields in Principal response: %s", meRaw)
		}
		registration := `{"protocolVersion":1,"finger":"C3-device","channelType":"scope","accountID":"C3"}`
		apiCall(t, server.URL, "", "POST", "/api/channel", registration, 401)
		apiCall(t, server.URL, all.Key, "POST", "/api/channel", registration, 403)
		var reg morninghttp.RegistrationResp
		decode(apiCall(t, server.URL, registrar.Key, "POST", "/api/channel", registration, 200), &reg)
		apiCall(t, server.URL, all.Key, "GET", "/api/v1/channels/"+reg.ChannelID, "", 403)
		if _, err := app.channels.Register(t.Context(), "", true, model.Channel{ChannelType: "scope", AccountID: "local", Finger: "local-device"}); err != nil {
			t.Fatal("local registration", err)
		}
	})
}
