package chat

import (
	"context"
	"encoding/json/v2"
	"sync"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/setting"
	"github.com/vibeidle/morning/pkg/database"
)

func TestChatSessionPinsProviderAndFallsBackWhenUnavailable(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		var mu sync.Mutex
		var seen []string
		fixture := newTurnFixture(t, store, handle, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			mu.Lock()
			seen = append(seen, req.Model.ProviderID)
			mu.Unlock()
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
		})
		settings := setting.New(store)
		aiService := ai.New(store, settings, fixture.service.tools, nil)
		key := "test-key"
		for _, id := range []string{"p1", "p2"} {
			if _, err := aiService.CreateProvider(ctx, id, model.ProviderInput{
				Name:    id,
				Preset:  "custom-responses",
				BaseURL: "http://127.0.0.1:1/v1",
				APIKey:  &key,
				Weight:  1,
				Models: []llm.ModelConfig{
					{ID: "shared-model", ContextWindow: 16000, ToolCalling: new(true)},
				},
			}); err != nil {
				t.Fatalf("create provider %s: %v", id, err)
			}
		}
		rawCfg, err := json.Marshal(model.ChatConfig{
			ModelID:        "shared-model",
			MaxSteps:       4,
			TimeoutSeconds: 10,
		})
		if err != nil {
			t.Fatal(err)
		}
		fixture.service.settings = turnSettings{string(rawCfg)}
		fixture.service.resources = aiService

		runTurn := func(ref model.SessionRef, text string) (model.ChatExecution, string) {
			t.Helper()
			before := len(seen)
			exec, err := fixture.service.Start(ctx, fixture.subject, ref, model.OutboxContentItem{
				Type:    base.MessageTypeText,
				Content: text,
			}, nil)
			if err != nil {
				t.Fatalf("Start(%q): %v", text, err)
			}
			if err := fixture.service.Wait(ctx, exec.AgentSessionID, exec.InputEntryID); err != nil {
				t.Fatalf("Wait(%q): %v", text, err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(seen) != before+1 {
				t.Fatalf("turn %q recorded %d model calls, want 1", text, len(seen)-before)
			}
			return exec, seen[len(seen)-1]
		}

		firstExec, firstProvider := runTurn(model.SessionRef{}, "turn 1")
		if firstProvider != "p1" && firstProvider != "p2" {
			t.Fatalf("unexpected first provider %q", firstProvider)
		}
		sessionRef := model.SessionRef{SessionID: firstExec.SessionID}
		for i := 2; i <= 10; i++ {
			_, got := runTurn(sessionRef, "turn")
			if got != firstProvider {
				t.Fatalf("turn %d drifted to provider %q, want pinned %q (history=%v)", i, got, firstProvider, seen)
			}
		}

		otherProvider := "p2"
		if firstProvider == "p2" {
			otherProvider = "p1"
		}
		if _, err := aiService.UpdateProvider(ctx, firstProvider, model.ProviderUpdate{Disabled: new(true)}); err != nil {
			t.Fatalf("disable %s: %v", firstProvider, err)
		}
		_, fallback := runTurn(sessionRef, "after disable")
		if fallback != otherProvider {
			t.Fatalf("turn after disabling %s used %q, want %q", firstProvider, fallback, otherProvider)
		}

		if _, err := aiService.UpdateProvider(ctx, firstProvider, model.ProviderUpdate{Disabled: new(false)}); err != nil {
			t.Fatalf("re-enable %s: %v", firstProvider, err)
		}
		_, keptFallback := runTurn(sessionRef, "after re-enable")
		if keptFallback != otherProvider {
			t.Fatalf("turn after re-enabling %s drifted to %q, want updated pin %q", firstProvider, keptFallback, otherProvider)
		}

		if err := aiService.DeleteProvider(ctx, otherProvider); err != nil {
			t.Fatalf("delete %s: %v", otherProvider, err)
		}
		_, afterDelete := runTurn(sessionRef, "after delete")
		if afterDelete != firstProvider {
			t.Fatalf("turn after deleting %s used %q, want %q", otherProvider, afterDelete, firstProvider)
		}
	})
}
