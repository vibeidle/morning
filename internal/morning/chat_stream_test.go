package morning

import (
	"bufio"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/vibeidle/morning/internal/agent"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	morninghttp "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/testutil"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/xlog"
)

// TestChannelChatStream exercises real HTTP, model streaming, persistence and Run ownership.
func TestChannelChatStream(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		cfg := loadConfig(t)
		cfg.Database.Backend = string(connection.Backend)
		cfg.Database.SQLitePath = connection.SQLite.Path
		cfg.Database.PostgresDSN = connection.Postgres.DSN
		logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
		if err != nil {
			t.Fatal(err)
		}
		defer logs.Close()
		app, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
		if err != nil {
			t.Fatal(err)
		}
		defer app.Close()
		app.chat.SetTurnSidecar(nil)
		server := httptest.NewServer(app.http.Handler())
		defer server.Close()

		key := "test-admin-key"
		credential, err := app.keys.GetByKey(t.Context(), key)
		if err != nil {
			t.Fatal(err)
		}
		call := func(method, path, body string, status int) jsontext.Value {
			t.Helper()
			return apiCall(t, server.URL, key, method, path, body, status)
		}
		decode := func(raw []byte, value any) {
			t.Helper()
			if err := json.Unmarshal(raw, value); err != nil {
				t.Fatal(err)
			}
		}
		root := "/api/v1/chat"
		var analysisSession string
		for _, mode := range []string{"complete", "disconnect", "cancel", "failure", "tool", "cookie"} {
			t.Run(mode, func(t *testing.T) {
				streamKey, senderID := key, string(credential.ID)
				if mode == "tool" {
					streamKey, senderID = key, string(credential.ID)
				}
				released := make(chan struct{})
				release := sync.OnceFunc(func() { close(released) })
				defer release()
				var calls atomic.Int32
				provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					n := calls.Add(1)
					var request struct {
						Stream bool           `json:"stream"`
						Text   jsontext.Value `json:"text"`
					}
					if err := json.UnmarshalRead(r.Body, &request); err != nil || !request.Stream || len(request.Text) > 0 {
						t.Error("Chat must request plain text streaming", request, err)
					}
					w.Header().Set("Content-Type", "text/event-stream")
					flush := func(value string) { fmt.Fprint(w, "data: "+value+"\n\n"); w.(http.Flusher).Flush() }
					if mode == "tool" && n == 1 {
						flush(`{"type":"response.completed","response":{"id":"tool","status":"completed","output":[{"type":"function_call","name":"call","call_id":"tasks","arguments":"{\"name\":\"automation.list\",\"args\":{}}"}]}}`)
						return
					}
					flush(`{"type":"response.output_text.delta","delta":"你好"}`)
					select {
					case <-released:
					case <-r.Context().Done():
						return
					}
					if mode == "failure" {
						return
					}
					flush(`{"type":"response.output_text.delta","delta":"，已完成"}`)
					flush(`{"type":"response.completed","response":{"id":"final","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"你好，已完成"}]}]}}`)
				}))
				defer provider.Close()
				call("POST", "/api/v1/modelproviders", fmt.Sprintf(`{"id":"stream","preset":"custom-responses","baseURL":%q,"models":[{"modelID":"test","kind":"llm","contextWindow":65536,"streaming":true,"toolCalling":true}]}`, provider.URL), 200)
				call("PUT", root+"/config", `{"modelID":"stream/test","maxSteps":3,"timeoutSeconds":20}`, 200)
				var session morninghttp.SessionResp

				req, err := http.NewRequestWithContext(testutil.Context(t), "POST", server.URL+root+"/messages", strings.NewReader(fmt.Sprintf(`{"sessionID":%q,"stream":true,"contents":[{"type":"text","content":"hello"}]}`, session.ID)))
				if err != nil {
					t.Fatal(err)
				}
				if mode == "cookie" {
					for _, cookie := range chatAdminCookies(t, server, key) {
						req.AddCookie(cookie)
					}
					req.Header.Set("Origin", server.URL)
					req.Header.Set("Sec-Fetch-Site", "same-origin")
				} else {
					req.Header.Set("Authorization", "Bearer "+streamKey)
				}
				req.Header.Set("Content-Type", "application/json")
				client := server.Client()
				resp, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" {
					t.Fatal(resp.Status, resp.Header)
				}
				scanner := bufio.NewScanner(resp.Body)
				var frames []morninghttp.ChatStreamEvent
				var sentFrameJSON string
				next := func() morninghttp.ChatStreamEvent {
					t.Helper()
					for scanner.Scan() {
						if line, ok := strings.CutPrefix(scanner.Text(), "data: "); ok {
							if len(frames) == 0 {
								sentFrameJSON = line
							}
							var event morninghttp.ChatStreamEvent
							decode([]byte(line), &event)
							frames = append(frames, event)
							return event
						}
					}
					t.Fatal("unexpected stream end", scanner.Err())
					return morninghttp.ChatStreamEvent{}
				}
				sent := next()
				if sent.Type != "sent" || len(sent.Messages) != 1 || sent.Messages[0].ID == "" || sent.Messages[0].SessionID == "" || sent.Data == nil || sent.Data.AgentSessionID == "" || sent.Data.InputEntryID == "" || sent.Data.SessionID != sent.Messages[0].SessionID {
					t.Fatal(sent)
				}
				if !strings.Contains(sentFrameJSON, `"isSelf":true`) {
					t.Fatalf("sent frame does not identify the user's message as self: %s", sentFrameJSON)
				}
				session.ID = sent.Data.SessionID
				if mode == "complete" {
					if session.ID == "" {
						t.Fatal("auto session missing from SSE sent", sent)
					}
					analysisSession = session.ID
				}
				want := "succeeded"
				if mode == "failure" {
					want = "failed"
				}
				if mode == "cancel" {
					want = "canceled"
				}
				var messageID string
				sawDelta := false
				for !sawDelta {
					ev := next()
					switch ev.Type {
					case "message":
						if ev.Message == nil {
							t.Fatal("message frame without message", ev)
						}
						if ev.Message.ID == sent.Messages[0].ID {
							t.Fatal("input message repeated as a message frame", ev)
						}
						messageID = ev.Message.ID
					case "submessage":
						if ev.MessageID == "" || ev.Submessage == nil {
							t.Fatal("invalid submessage frame", ev)
						}
						if messageID == "" {
							messageID = ev.MessageID
						}
						if ev.MessageID != messageID {
							t.Fatal("unstable turn message ID", ev)
						}
					case "submessage.delta":
						if ev.Delta != "你好" || ev.SubmessageID == "" {
							t.Fatal("invalid delta frame", ev)
						}
						if messageID == "" {
							messageID = ev.MessageID
						}
						if ev.MessageID != messageID {
							t.Fatal("unstable turn message ID", ev)
						}
						sawDelta = true
					default:
						t.Fatalf("unexpected frame before delta: %+v", ev)
					}
				}
				if base.BuiltinMessageID(messageID).Validate() != nil {
					t.Fatal("unstable message ID", messageID)
				}
				if mode == "disconnect" {
					resp.Body.Close()
				}
				if mode == "cancel" {
					apiCall(t, server.URL, key, "POST", root+"/sessions/"+session.ID+"/cancel", "", 200)
				} else {
					release()
				}
				if mode != "disconnect" {
					terminal := ""
					for {
						ev := next()
						if ev.Type == "error" {
							t.Fatalf("unexpected stream error: %+v", ev)
						}
						if ev.Type == "message" && ev.Message != nil && ev.Message.ID == messageID && ev.Message.Status != "" && ev.Message.Status != model.MessageStatusRunning {
							terminal = ev.Message.Status
						}
						if ev.Type == "done" {
							break
						}
					}
					if terminal != want {
						t.Fatalf("terminal message status %q, want %q", terminal, want)
					}
					checkFrames(t, frames, mode, sent, messageID)
				}
				if err := app.agents.Wait(t.Context(), agent.Handle{SessionID: base.AgentSessionID(sent.Data.AgentSessionID), InputEntryID: base.AgentEntryID(sent.Data.InputEntryID)}); err != nil {
					t.Fatal(err)
				}
				var entry morninghttp.AgentEntryResp
				decode(apiCall(t, server.URL, key, "GET", "/api/v1/agententries/"+sent.Data.InputEntryID, "", 200), &entry)
				done := entry.Execution
				if done == nil {
					t.Fatal("missing loop receipt")
				}
				if done.Status != want {
					t.Fatal(done)
				}
				var message morninghttp.MessageResp
				decode(call("GET", root+"/sessions/"+session.ID+"/messages/"+messageID, "", 200), &message)
				wantText := "你好，已完成"
				if want != "succeeded" {
					wantText = "你好"
				}
				if message.Content != wantText {
					t.Fatal("saved snapshot differs", message.Content)
				}
				if message.Status != want {
					t.Fatal(message.Status, want)
				}
				if mode == "complete" {
					for _, path := range []string{
						root + "/sessions/" + session.ID + "/messages",
					} {
						var response struct {
							Items    []morninghttp.MessageResp `json:"items"`
							Messages []morninghttp.MessageResp `json:"messages"`
						}
						decode(call("GET", path, "", 200), &response)
						messages := append(response.Items, response.Messages...)
						if len(messages) != 2 {
							t.Fatalf("%s: messages = %+v, want input and reply", path, messages)
						}
						for i, expected := range []struct{ id, content, sender, status string }{
							{sent.Messages[0].ID, "hello", senderID, ""},
							{messageID, "你好，已完成", "assistant", "succeeded"},
						} {
							m := messages[i]
							if m.ID != expected.id || m.Content != expected.content || m.SenderID != expected.sender || m.Status != expected.status || m.Media == nil || len(m.Media) != 0 || m.Mentions == nil || len(m.Mentions) != 0 {
								t.Fatalf("%s: message[%d] = %+v, want %+v with empty arrays", path, i, m, expected)
							}
						}
					}
				}
				if mode != "disconnect" {
					var blocks morninghttp.SubmessagesResp
					decode(call("GET", root+"/sessions/"+session.ID+"/messages/"+messageID+"/submessages?limit=500", "", 200), &blocks)
					for _, block := range blocks.Items {
						if block.Status != want {
							t.Fatalf("block status %q, want %q", block.Status, want)
						}
					}
					checkSubmessages(t, frames, message, blocks.Items, mode)
				}
				var outbox morninghttp.OutboxListResp
				decode(call("GET", "/api/v1/outbox", "", 200), &outbox)
				if outbox.Total != 0 {
					t.Fatal("Chat entered outbox")
				}
				call("PUT", "/api/v1/settings", `{"defaultModelID":""}`, 200)
				call("DELETE", "/api/v1/modelproviders/stream", "", 200)
			})
		}
		call("POST", "/api/v1/automations", fmt.Sprintf(`{"name":"Rejected chat analysis","sessionRules":[{"channelID":"","sessionIDs":[%q]}]}`, analysisSession), 400)

	})
}

// checkFrames asserts the public SSE contract: no legacy frames and standard submessage frames.
func checkFrames(t *testing.T, frames []morninghttp.ChatStreamEvent, mode string, sent morninghttp.ChatStreamEvent, messageID string) {
	t.Helper()
	var order []string
	sawTerminal, sawMessage, sawSubmessage, sawDelta, sawTool := false, false, false, false, false
	for _, f := range frames {
		switch f.Type {
		case "sent":
			if len(f.Messages) != 1 || f.Messages[0].ID == "" || f.Data == nil || f.Data.SessionID != sent.Data.SessionID {
				t.Fatal("invalid sent frame", f)
			}
			order = append(order, f.Type)
		case "message":
			sawMessage = true
			if f.Message == nil || f.Message.ID != messageID {
				t.Fatal("unexpected message frame", f.Message)
			}
			var p struct {
				Turn *struct {
					Status string `json:"status"`
				} `json:"turn"`
			}
			if err := json.Unmarshal(f.Message.Payload, &p); err != nil || p.Turn == nil {
				t.Fatal("turn message lacks payload.turn", string(f.Message.Payload), err)
			}
			if f.Message.Status == model.MessageStatusRunning {
				continue
			}
			sawTerminal = true
			order = append(order, "message:terminal")
		case "submessage":
			sawSubmessage = true
			if f.Submessage != nil && f.Submessage.Type == model.SubmessageTypeTool {
				sawTool = true
			}
			if f.MessageID != messageID || f.Submessage == nil || f.Submessage.ID == "" {
				t.Fatal("invalid submessage frame", f)
			}
			order = append(order, "submessage")
		case "submessage.delta":
			sawDelta = true
			if f.MessageID != messageID || f.SubmessageID == "" {
				t.Fatal("invalid submessage.delta frame", f)
			}
			order = append(order, "submessage.delta")
		case "done":
			order = append(order, f.Type)
		default:
			t.Fatal("unexpected frame type", f.Type)
		}
	}
	if !sawTerminal || !sawMessage || !sawSubmessage || !sawDelta {
		t.Fatal("missing frames", order)
	}
	if mode == "tool" && !sawTool {
		t.Fatal("missing tool submessage frame")
	}
	want := []string{"sent", "submessage", "submessage.delta", "message:terminal", "done"}
	i := 0
	for _, o := range order {
		if i < len(want) && o == want[i] {
			i++
		}
	}
	if i != len(want) {
		t.Fatal("frame order", order, "want subsequence", want)
	}
}

// checkSubmessages asserts streamed frames match the stored blocks by ID and type.
func checkSubmessages(t *testing.T, frames []morninghttp.ChatStreamEvent, detail morninghttp.MessageResp, blocks []morninghttp.SubmessageResp, mode string) {
	t.Helper()
	if detail.Submessages != nil {
		t.Fatal("on-demand blocks must not be inlined")
	}
	if int(detail.SubmessageCount) != len(blocks) {
		t.Fatalf("submessage count %d != %d blocks", detail.SubmessageCount, len(blocks))
	}
	byID := map[string]string{}
	for _, block := range blocks {
		byID[block.ID] = block.Type
	}
	seen := map[string]bool{}
	for _, f := range frames {
		switch f.Type {
		case "submessage":
			if f.Submessage == nil || byID[f.Submessage.ID] != f.Submessage.Type {
				t.Fatalf("streamed submessage %+v has no matching block in %v", f.Submessage, byID)
			}
			seen[f.Submessage.Type] = true
		case "submessage.delta":
			if _, ok := byID[f.SubmessageID]; !ok {
				t.Fatalf("delta targets unknown block %q", f.SubmessageID)
			}
		}
	}
	if !seen[model.SubmessageTypeText] || mode == "tool" && !seen[model.SubmessageTypeTool] {
		t.Fatal("stream missing text or tool submessages", seen)
	}
}
