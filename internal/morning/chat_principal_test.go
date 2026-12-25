package morning

import (
	"bufio"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/vibeidle/morning/internal/agent"
	base "github.com/vibeidle/morning/internal/base/model"
	morninghttp "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/testutil"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

// TestChatSteeringPrincipal follows authenticated HTTP input through the active model loop and real settings tools.
func TestChatSteeringPrincipal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		owner, sender      int
		stream, changesKey bool
	}{
		{name: "key_into_admin_stream", owner: 0, sender: 1, stream: true},
		{name: "key_into_admin_json", owner: 0, sender: 1},

		{name: "same_admin", owner: 0, sender: 0, changesKey: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
				app := startAssembledApp(t, connection)
				app.chat.SetTurnSidecar(nil)
				server := httptest.NewServer(app.http.Handler())
				defer server.Close()
				const adminKey = "test-admin-key"
				decode := func(raw []byte, value any) {
					t.Helper()
					if err := json.Unmarshal(raw, value); err != nil {
						t.Fatal(err)
					}
				}
				call := func(method, path, body string) jsontext.Value {
					t.Helper()
					return apiCall(t, server.URL, adminKey, method, path, body, 200)
				}
				root := "/api/v1/chat"
				keys := []string{adminKey}
				for range 2 {
					var key morninghttp.APIKeyResp
					decode(apiCall(t, server.URL, adminKey, "POST", "/api/v1/apikeys", `{"name":"steering test","allChannels":true}`, 201), &key)
					keys = append(keys, key.Key)
				}
				initialSettings, err := app.settings.System(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				entered, released := make(chan struct{}), make(chan struct{})
				release := sync.OnceFunc(func() { close(released) })
				var mu sync.Mutex
				var requests []string
				const supplement = "STEER_UPDATE_SETTINGS"
				const changed = "UNAUTHORIZED_SETTING_EFFECT"
				provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					raw, err := io.ReadAll(r.Body)
					if err != nil {
						t.Error(err)
						return
					}
					mu.Lock()
					requests = append(requests, string(raw))
					n := len(requests)
					mu.Unlock()
					if n == 1 {
						close(entered)
						select {
						case <-released:
						case <-r.Context().Done():
							return
						}
					}
					w.Header().Set("Content-Type", "text/event-stream")
					if n == 2 && strings.Contains(string(raw), supplement) && (tc.owner != tc.sender || tc.changesKey) {
						fmt.Fprint(w, "data: "+`{"type":"response.completed","response":{"id":"tool","status":"completed","output":[{"type":"function_call","name":"call","call_id":"settings","arguments":"{\"name\":\"system.set\",\"args\":{\"op\":\"reset_jwt\"}}"}]}}`+"\n\n")
						return
					}
					fmt.Fprint(w, "data: "+`{"type":"response.completed","response":{"id":"reply","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Synthetic reply"}]}]}}`+"\n\n")
				}))
				defer provider.Close()
				defer release()
				call("POST", "/api/v1/modelproviders", fmt.Sprintf(`{"id":"steer","preset":"custom-responses","baseURL":%q,"models":[{"modelID":"test","kind":"llm","contextWindow":65536,"streaming":true,"toolCalling":true}]}`, provider.URL))
				call("PUT", root+"/config", `{"modelID":"steer/test","maxSteps":4,"timeoutSeconds":20}`)
				initial, err := http.NewRequestWithContext(testutil.Context(t), "POST", server.URL+root+"/messages", strings.NewReader(`{"stream":true,"contents":[{"type":"text","content":"Initial request"}]}`))
				if err != nil {
					t.Fatal(err)
				}
				initial.Header.Set("Authorization", "Bearer "+keys[tc.owner])
				initial.Header.Set("Content-Type", "application/json")
				initialResponse, err := server.Client().Do(initial)
				if err != nil {
					t.Fatal(err)
				}
				defer initialResponse.Body.Close()
				reader := bufio.NewReader(initialResponse.Body)
				line, err := reader.ReadString('\n')
				if err != nil || initialResponse.StatusCode != http.StatusOK {
					t.Fatalf("initial stream: status=%d line=%s err=%v", initialResponse.StatusCode, line, err)
				}
				var first morninghttp.ChatStreamEvent
				decode([]byte(strings.TrimPrefix(line, "data: ")), &first)
				if first.Type != "sent" || first.Data == nil {
					t.Fatal("missing active execution", first)
				}
				select {
				case <-entered:
				case <-testutil.Context(t).Done():
					t.Fatal("model never reached the barrier")
				}
				var sessions morninghttp.SessionsResp
				apiCall(t, server.URL, adminKey, "PUT", root+"/config", `{"permissionMode":"full_access"}`, 200)
				decode(apiCall(t, server.URL, adminKey, "GET", root+"/sessions", "", 200), &sessions)
				if len(sessions.Items) != 1 || sessions.Items[0].ID != first.Data.SessionID {
					t.Fatalf("sender cannot locate active session: %+v", sessions)
				}
				body := fmt.Sprintf(`{"sessionID":%q,"stream":%t,"contents":[{"type":"text","content":%q}]}`, sessions.Items[0].ID, tc.stream, supplement)
				req, err := http.NewRequestWithContext(testutil.Context(t), "POST", server.URL+root+"/messages", strings.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Authorization", "Bearer "+keys[tc.sender])
				req.Header.Set("Content-Type", "application/json")
				resp, err := server.Client().Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				release()
				raw, err := io.ReadAll(resp.Body)
				if err != nil {
					t.Fatal(err)
				}
				same := tc.owner == tc.sender
				wantStatus := http.StatusForbidden
				if same {
					wantStatus = http.StatusOK
					var response struct {
						Data morninghttp.ChatSendResp `json:"data"`
					}
					decode(raw, &response)
					if response.Data.Data == nil || response.Data.Data.AgentSessionID != first.Data.AgentSessionID || response.Data.Data.InputEntryID != first.Data.InputEntryID {
						t.Error("same-principal supplement did not join the active turn")
					}
				}
				if resp.StatusCode != wantStatus {
					t.Errorf("supplement status=%d, want=%d: %s", resp.StatusCode, wantStatus, raw)
				}
				if !same && (strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream")) {
					t.Errorf("cross-principal input did not receive a clear conflict before streaming: %s", raw)
				}
				if err := app.agents.Wait(t.Context(), agent.Handle{SessionID: base.AgentSessionID(first.Data.AgentSessionID), InputEntryID: base.AgentEntryID(first.Data.InputEntryID)}); err != nil {
					t.Fatal(err)
				}
				initialOutput, err := io.ReadAll(reader)
				if err != nil || !strings.Contains(string(initialOutput), `"type":"done"`) || strings.Contains(string(initialOutput), `"type":"error"`) {
					t.Fatalf("initial stream did not complete: %s err=%v", initialOutput, err)
				}
				settings, err := app.settings.System(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				wantCalls := 1
				if same {
					wantCalls = 2
				}
				if tc.changesKey {
					wantCalls = 3
				}
				if (settings.JWTPrivateKey != initialSettings.JWTPrivateKey) != tc.changesKey {
					t.Error("signing setting changed outside initiating principal authority")
				}
				mu.Lock()
				modelInput := strings.Join(requests, "\n")
				count := len(requests)
				mu.Unlock()
				if count != wantCalls || strings.Contains(modelInput, supplement) != same {
					t.Errorf("model calls=%d want=%d, supplement admitted=%t want=%t", count, wantCalls, strings.Contains(modelInput, supplement), same)
				}
				if !same {
					view := string(raw)
					var messages morninghttp.MessagesResp
					messagePath := root + "/sessions/" + first.Data.SessionID + "/messages"
					apiCall(t, server.URL, keys[tc.sender], "GET", messagePath, "", 403)
					visible := apiCall(t, server.URL, adminKey, "GET", messagePath, "", 200)
					view += string(visible)
					decode(visible, &messages)
					for _, message := range messages.Items {
						view += string(apiCall(t, server.URL, adminKey, "GET", messagePath+"/"+message.ID+"/submessages", "", 200))
					}
					apiCall(t, server.URL, keys[tc.sender], "GET", "/api/v1/agentsessions/"+first.Data.AgentSessionID+"/entries", "", 403)
					for _, forbidden := range []string{supplement, changed, "function_call_output", `"type":"tool"`} {
						if strings.Contains(view+modelInput, forbidden) {
							t.Errorf("rejected input or restricted tool output reached sender/model: %s", forbidden)
						}
					}
				} else if tc.changesKey && !strings.Contains(modelInput, "function_call_output") {
					t.Error("administrator positive control never returned the settings tool result to the model")
				}
			})
		})
	}
}
