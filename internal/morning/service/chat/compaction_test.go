package chat

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/pkg/errors"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

type compactionAccounts struct{ active bool }

func (a *compactionAccounts) Get(context.Context, string) (*auth.Principal, error) {
	if !a.active {
		return nil, errors.ErrUnauthenticated
	}
	return &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}, nil
}

type compactionModel func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error)

func (f compactionModel) Generate(ctx context.Context, req llm.Request, emit func(llm.Event) error) (llm.Response, error) {
	return f(ctx, req, emit)
}

func TestChatCompactionDoesNotPublishOrReplaceAnswer(t *testing.T) {
	databasetest.Serial("synctest bubble owns timers and goroutine lifecycle")
	for _, mode := range []string{"success", "oversized", "revoked"} {
		t.Run(mode, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
				synctest.Test(t, func(t *testing.T) {
					t.Cleanup(func() {
						if err := h.Close(); err != nil {
							t.Error(err)
						}
					})
					agentStore := agentdb.New(h)
					agents := agent.NewService(agentStore)
					defer agents.Close()
					ref := model.SessionRef{SessionID: string(base.NewBuiltinSessionID())}
					if err := store.CreateChatSession(t.Context(), model.ChatSession{ID: ref.SessionID}); err != nil {
						t.Fatal(err)
					}
					response := func(text string) llm.Response {
						return llm.Response{Status: "completed", Text: text, Message: llm.TextMessage(llm.RoleAssistant, text), Usage: &llm.Usage{Input: 123, Output: 12, Total: 135}}
					}
					session, err := agentStore.Resolve(t.Context(), "", "", "")
					if err != nil {
						t.Fatal(err)
					}
					req := agent.Request{MaxSteps: 1, TimeoutSeconds: 10, Model: llm.Request{Model: llm.ResolvedModel{Protocol: "openai-responses", ForwardID: "test", Info: llm.ModelInfo{ContextWindow: 16000}}, Instructions: "Current policy", Messages: []llm.Message{llm.TextMessage(llm.RoleUser, "Continue our work")}}}
					_, err = agents.Run(t.Context(), agent.Call{SessionID: session.ID, Request: req, Model: compactionModel(func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
						return response(strings.Repeat("historical answer ", 350)), nil
					})})
					if err != nil {
						t.Fatal(err)
					}
					accounts := &compactionAccounts{active: mode != "revoked"}
					calls, summaries := 0, 0
					var events []model.ChatEvent
					service := &Service{store: store, accounts: accounts, model: compactionModel(func(ctx context.Context, r llm.Request, emit func(llm.Event) error) (llm.Response, error) {
						calls++
						text := "PUBLIC ANSWER"
						if strings.Contains(r.Instructions, "Compact the conversation") {
							summaries++
							text = "INTERNAL SUMMARY"
							if mode == "oversized" {
								text = strings.Repeat(text, 200)
							}
						}
						if emit != nil {
							if err := emit(llm.Event{Type: "text_delta", Delta: text}); err != nil {
								return llm.Response{}, err
							}
						}
						return response(text), nil
					})}
					turnID := string(base.NewBuiltinMessageID())
					if err := store.AppendChatMessage(t.Context(), model.ChatMessage{ID: turnID, SessionID: ref.SessionID, SenderID: "assistant", Type: base.MessageTypeText, Time: time.Now()}); err != nil {
						t.Fatal(err)
					}
					a := &access{s: service, cfg: model.RunConfig{Subject: auth.LocalAdmin, Sessions: []model.SessionRef{ref}}, turnID: turnID, events: func(e model.ChatEvent) { events = append(events, e) }}
					req.Model.Model.Info.ContextWindow = 2000
					_, err = agents.Run(t.Context(), agent.Call{SessionID: session.ID, Request: req, Model: a})
					if (err != nil) != (mode != "success") {
						t.Fatal("unexpected execution result", err)
					}
					if mode == "revoked" {
						if calls != 0 {
							t.Fatal("revoked account reached model", calls)
						}
						return
					}
					if summaries == 0 {
						t.Fatal("test did not trigger compaction")
					}
					for _, e := range events {
						if strings.Contains(e.Delta, "INTERNAL SUMMARY") {
							t.Fatal("internal summary published to Chat")
						}
					}
					if mode == "success" {
						if len(events) != 3 || events[0].Type != "submessage" || events[1].Type != "submessage.delta" || events[2].Type != "submessage" {
							t.Fatal("public answer was not streamed normally", len(events))
						}
						if events[0].Submessage == nil || events[0].Submessage.Content != "" || events[1].Delta != "PUBLIC ANSWER" || events[1].SubmessageID != events[0].Submessage.ID {
							t.Fatal("submessage delta", events[0], events[1])
						}
						if events[2].Submessage == nil || events[2].Submessage.Content != "PUBLIC ANSWER" || events[2].Submessage.ID != events[0].Submessage.ID {
							t.Fatal("final submessage", events[2])
						}
					}
					if mode == "oversized" && len(events) != 0 {
						t.Fatal("failed compaction replaced public answer state")
					}
					entries, err := agentStore.Entries(t.Context(), session.ID, "", 0, 0, 100)
					if err != nil {
						t.Fatal(err)
					}
					recorded := 0
					for _, e := range entries {
						if e.Kind == "compaction" {
							recorded++
							if e.Status != "succeeded" || e.RequestContentID == "" || !strings.Contains(string(e.Usage.Bytes()), "123") {
								t.Fatal("compaction lost request, status or usage", e)
							}
						}
					}
					if recorded != summaries {
						t.Fatal("compaction call was not recorded", recorded, summaries)
					}
				})
			})
		})
	}
}
