package morning

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/conf"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

// extensionSource is a Channel with one extension tool beyond the standard protocol set.
type extensionSource struct{}

func (extensionSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "frozen", AccountID: "frozen-fixture"}, nil
}
func (extensionSource) ToolNames() []string { return []string{channelclient.ToolSessionList} }
func (extensionSource) ToolSpecs() []channelclient.ToolSpec {
	return []channelclient.ToolSpec{{Name: "archive.list", Description: "List archived messages", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`)}}
}

type frozenRequest struct {
	instructions string
	userText     string
	compaction   bool
}

// TestChatInstructionsStayFrozenWithinSession checks the actual provider requests of one session across turns,
// a Channel coming online, a Skill edit and a compaction: Instructions never change and the delta rides the user message.
func TestChatInstructionsStayFrozenWithinSession(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		app := startAssembledApp(t, connection, func(c *conf.Config) { c.ModelProviders = nil })
		app.chat.SetTurnSidecar(nil)
		server := httptest.NewServer(app.http.Handler())
		defer server.Close()
		call := func(method, path, body string) jsontext.Value {
			t.Helper()
			return apiCall(t, server.URL, "test-admin-key", method, path, body, 200)
		}
		var mu sync.Mutex
		var requests []frozenRequest
		long := false
		provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
				return
			}
			var request struct {
				Instructions string `json:"instructions"`
				Input        []struct {
					Role    string         `json:"role"`
					Content jsontext.Value `json:"content"`
				} `json:"input"`
			}
			if err := json.Unmarshal(raw, &request); err != nil {
				t.Error(err)
				return
			}
			seen := frozenRequest{instructions: request.Instructions, compaction: strings.Contains(request.Instructions, "Compact the conversation")}
			for _, item := range request.Input {
				if item.Role != "user" {
					continue
				}
				var parts []struct {
					Text string `json:"text"`
				}
				if json.Unmarshal(item.Content, &seen.userText) != nil && json.Unmarshal(item.Content, &parts) == nil && len(parts) > 0 {
					seen.userText = parts[len(parts)-1].Text
				}
			}
			mu.Lock()
			requests = append(requests, seen)
			text := "Fixture reply."
			if long && !seen.compaction {
				text = strings.Repeat("archived history detail ", 1500)
			}
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if err := json.MarshalWrite(w, map[string]any{"id": "fixture", "status": "completed", "output": []any{map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]string{"type": "output_text", "text": text}}}}}); err != nil {
				t.Error(err)
			}
		}))
		defer provider.Close()
		call("POST", "/api/v1/modelproviders", fmt.Sprintf(`{"id":"fixture","preset":"custom-responses","baseURL":%q,"models":[{"modelID":"fixture-model","contextWindow":16000,"streaming":false,"toolCalling":true}]}`, provider.URL))
		call("PUT", "/api/v1/settings", `{"defaultModelID":"fixture-model"}`)
		call("POST", "/api/v1/skills", `{"id":"house_rules","name":"House rules","content":"Rule version one."}`)

		ref := model.SessionRef{}
		turn := func(text string) []frozenRequest {
			t.Helper()
			mu.Lock()
			from := len(requests)
			mu.Unlock()
			execution, err := app.chat.Start(t.Context(), auth.LocalAdmin, ref, model.OutboxContentItem{Type: base.MessageTypeText, Content: text}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := app.chat.Wait(t.Context(), execution.AgentSessionID, execution.InputEntryID); err != nil {
				t.Fatal(err)
			}
			ref = model.SessionRef{SessionID: execution.SessionID}
			mu.Lock()
			defer mu.Unlock()
			return append([]frozenRequest(nil), requests[from:]...)
		}
		datePattern := regexp.MustCompile(`\[morning host context\]\nLocal date: \d{4}-\d{2}-\d{2} \(`)

		first := turn("first turn /house_rules")
		if len(first) != 1 || !datePattern.MatchString(first[0].userText) || !strings.HasPrefix(first[0].userText, "first turn /house_rules") {
			t.Fatalf("first turn request = %+v", first)
		}
		if !strings.Contains(first[0].userText, "[invoked skills for this turn]\nRule version one.") {
			t.Fatalf("first turn did not expand /house_rules into turn context: %q", first[0].userText)
		}
		frozen := first[0].instructions
		if strings.Contains(frozen, "Rule version one.") {
			t.Fatalf("invoked skill leaked into frozen instructions:\n%s", frozen)
		}
		for _, want := range []string{"Dynamic capabilities at session start", "prefer one execute script"} {
			if !strings.Contains(frozen, want) {
				t.Fatalf("frozen Instructions lack %q:\n%s", want, frozen)
			}
		}
		if strings.Contains(frozen, "archive.list") || strings.Contains(first[0].userText, "Channel") {
			t.Fatal("Channel appeared before it connected", frozen, first[0].userText)
		}

		channeltest.Connect(t, app.channels, extensionSource{}, nil)
		call("PUT", "/api/v1/skills/house_rules", `{"content":"Rule version two."}`)
		second := turn("second turn /house_rules")
		if len(second) != 1 || second[0].instructions != frozen {
			t.Fatalf("Instructions changed after a Channel and Skill change:\n%s\n---\n%s", frozen, second[0].instructions)
		}
		if !strings.Contains(second[0].userText, "[invoked skills for this turn]\nRule version two.") {
			t.Fatalf("second turn did not expand updated /house_rules: %q", second[0].userText)
		}
		if !strings.Contains(second[0].userText, "is now online with: archive.list") || strings.Contains(second[0].userText, channelclient.ToolSessionList) {
			t.Fatalf("second turn delta = %q", second[0].userText)
		}

		mu.Lock()
		long = true
		mu.Unlock()
		turn("long answer")
		turn("another long answer")
		mu.Lock()
		long = false
		mu.Unlock()
		after := turn("after compaction")
		compacted := false
		mu.Lock()
		for _, request := range requests {
			if request.compaction {
				compacted = true
				continue
			}
			if request.instructions != frozen {
				t.Errorf("a session request changed Instructions:\n%s", request.instructions)
			}
		}
		mu.Unlock()
		if !compacted {
			t.Fatal("fixture did not trigger compaction")
		}
		if len(after) == 0 || !datePattern.MatchString(after[len(after)-1].userText) {
			t.Fatalf("post-compaction request = %+v", after)
		}
	})
}
