package chat

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/channel"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

// catalogCall wraps one catalog tool in the frozen first-turn call declaration.
func catalogCall[T ~string | ~[]byte](id, name string, args T) llm.ToolCall {
	return llm.ToolCall{ID: id, Name: "call", Arguments: jsontext.Value(`{"name":"` + name + `","args":` + string(args) + `}`)}
}

// toolCallFor addresses a tool the way the request declares it: directly when declared by name, otherwise through call.
func toolCallFor(req llm.Request, id, name string, args jsontext.Value) llm.ToolCall {
	for _, declared := range req.Tools {
		if declared.Name == name {
			return llm.ToolCall{ID: id, Name: name, Arguments: args}
		}
	}
	return catalogCall(id, name, args)
}

func toolCallsResponse(calls ...llm.ToolCall) llm.Response {
	parts := make([]llm.Part, len(calls))
	for i := range calls {
		parts[i] = llm.Part{Type: llm.PartToolCall, ToolCall: &calls[i]}
	}
	return llm.Response{Status: "completed", Message: llm.Message{Role: llm.RoleAssistant, Parts: parts}, ToolCalls: calls}
}

func TestChatCorrectsUnknownChannelInSameTurn(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		source, err := store.EnsureChannel(t.Context(), "fixture", "account")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveGroup(t.Context(), model.Group{ChannelID: source.ID, ID: "team", Name: "Fixture team"}, nil); err != nil {
			t.Fatal(err)
		}
		phase := 0
		f := newTurnFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			phase++
			switch phase {
			case 1:
				return toolCallsResponse(catalogCall("missing", "channel.directory", `{"channelID":"invented-channel","kind":"groups"}`), catalogCall("clock", "channel.list", `{}`)), nil
			case 2:
				got := map[string]llm.Message{}
				for _, m := range req.Messages {
					if m.Role == llm.RoleTool {
						got[m.ToolCallID] = m
					}
				}
				if !got["missing"].IsError || !strings.Contains(got["missing"].Text(), "invented-channel") || !strings.Contains(got["missing"].Text(), "channel.list") || got["clock"].IsError || got["clock"].Text() == "" {
					t.Errorf("recovery context: %+v", got)
				}
				return toolCallsResponse(catalogCall("discover", "channel.list", `{}`)), nil
			case 3:
				if !strings.Contains(req.Messages[len(req.Messages)-1].Text(), string(source.ID)) {
					t.Error("discovery did not supply source ID")
				}
				return toolCallsResponse(catalogCall("corrected", "channel.directory", `{"channelID":"`+string(source.ID)+`","kind":"groups"}`)), nil
			default:
				if !strings.Contains(req.Messages[len(req.Messages)-1].Text(), "Fixture team") {
					t.Error("corrected tool did not read actual groups")
				}
				return llm.Response{Status: "completed", Text: "Found Fixture team", Message: llm.TextMessage(llm.RoleAssistant, "Found Fixture team")}, nil
			}
		})
		registry := f.service.tools
		channels := f.service.channels.(*channel.Service)
		if err := registry.Register(morningtool.ChannelEntries(morningtool.WithChannelResolver(f.service.accounts, channels), channels, &morningtool.Late[morningtool.LocalAgents]{})...); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(model.ChatConfig{MaxSteps: 4, TimeoutSeconds: 10})
		if err != nil {
			t.Fatal(err)
		}
		f.service.settings = turnSettings{string(raw)}
		streamed := map[string]model.Submessage{}
		run, err := f.service.Start(t.Context(), f.subject, f.ref, model.OutboxContentItem{Type: base.MessageTypeText, Content: "Find groups"}, func(e model.ChatEvent) {
			if e.Submessage != nil {
				streamed[e.Submessage.ID] = *e.Submessage
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		f.wait(t, run)
		turn := turnMessage(t, f)
		stats := turnOf(t, turn).Turn.Stats
		if turn.Status != "succeeded" || turn.Content != "Found Fixture team" || stats.Tools != 4 || stats.FailedTools != 1 {
			t.Fatalf("turn=%+v stats=%+v", turn, stats)
		}
		blocks := turnBlocks(t, store, f.ref, turn.ID)
		if len(blocks.Items) != 5 {
			t.Fatalf("want four tool blocks and the final answer, got %d", len(blocks.Items))
		}
		remaining := map[string]string{"missing": "failed", "clock": "succeeded", "discover": "succeeded", "corrected": "succeeded"}
		for _, b := range blocks.Items {
			if b.Type != model.SubmessageTypeTool {
				continue
			}
			data, err := b.DecodeSubmessageData()
			if err != nil {
				t.Fatal(err)
			}
			wantStatus, ok := remaining[data.CallID]
			if !ok {
				t.Fatalf("unexpected or duplicate call block: %q", data.CallID)
			}
			delete(remaining, data.CallID)
			if data.CallID == "missing" {
				if !strings.Contains(data.Error, "invented-channel") {
					t.Error("missing error on failed block", data)
				}
			}
			live, err := streamed[b.ID].DecodeSubmessageData()
			if err != nil || b.Status != wantStatus || streamed[b.ID].Status != b.Status || live.Error != data.Error || live.Output != data.Output {
				t.Fatalf("stream/reload disagree: stored=%+v streamed=%+v err=%v", b, streamed[b.ID], err)
			}
		}
		if len(remaining) != 0 {
			t.Fatalf("missing call blocks: %v", remaining)
		}
	})
}

func TestChatFatalBatchProjectionAndNextTurn(t *testing.T) {
	t.Parallel()
	for _, canceled := range []bool{false, true} {
		t.Run(map[bool]string{false: "permission", true: "canceled"}[canceled], func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
				next := false
				f := newTurnFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
					if next {
						seen := map[string]int{}
						for _, msg := range req.Messages {
							if msg.Role == llm.RoleTool {
								seen[msg.ToolCallID]++
								if msg.IsError != (msg.ToolCallID != "first") {
									t.Error("replay flag lost", msg)
								}
							}
						}
						if len(seen) != 3 || seen["first"] != 1 || seen["second"] != 1 || seen["last"] != 1 {
							t.Errorf("replay pairing: %v", seen)
						}
						return llm.Response{Status: "completed", Text: "next answer", Message: llm.TextMessage(llm.RoleAssistant, "next answer")}, nil
					}
					for _, msg := range req.Messages {
						if msg.Role == llm.RoleTool {
							t.Error("fatal turn continued")
							return llm.Response{}, errors.ErrInternal
						}
					}
					return toolCallsResponse(catalogCall("first", "effect", jsontext.Value(`{"action":"first"}`)), catalogCall("second", "effect", jsontext.Value(`{"action":"second"}`)), catalogCall("last", "effect", jsontext.Value(`{"action":"last"}`))), nil
				})
				var ledger []string
				err := f.service.tools.Register(tool.Entry{Definition: tool.ToolDefinition{ID: "effect", Name: "Effect", TimeoutSeconds: 1, InputSchema: jsontext.Value(`{"type":"object"}`)}, Execute: func(ctx context.Context, _ tool.ResolvedTool, args jsontext.Value) (string, error) {
					if strings.Contains(string(args), "second") {
						if canceled {
							if err := f.agents.Cancel(ctx, base.AgentSessionID(model.ToolCallerFrom(ctx).ID)); err != nil {
								t.Error(err)
							}
							return "", context.Canceled
						}
						return "", errors.ErrPermissionDenied.New("Permission revoked")
					}
					ledger = append(ledger, string(args))
					return "effect saved", nil
				}})
				if err != nil {
					t.Fatal(err)
				}
				f.service.settings = turnSettings{`{"permissionMode":"full_access","maxSteps":3,"timeoutSeconds":10}`}
				streamed := map[string]model.Submessage{}
				run, err := f.service.Start(t.Context(), f.subject, f.ref, model.OutboxContentItem{Type: base.MessageTypeText, Content: "perform batch"}, func(e model.ChatEvent) {
					if e.Submessage != nil {
						streamed[e.Submessage.ID] = *e.Submessage
					}
				})
				if err != nil {
					t.Fatal(err)
				}
				f.wait(t, run)
				turn := turnMessage(t, f)
				want := "failed"
				if canceled {
					want = "canceled"
				}
				if turn.Status != want || len(ledger) != 1 || ledger[0] != `{"action":"first"}` {
					t.Fatalf("fatal turn=%+v ledger=%v", turn, ledger)
				}
				blocks := turnBlocks(t, store, f.ref, turn.ID)
				if len(blocks.Items) != 3 {
					t.Fatalf("want all three requested call blocks, got %d", len(blocks.Items))
				}
				remaining := map[string]string{"first": "succeeded", "second": want, "last": want}
				for _, b := range blocks.Items {
					d, err := b.DecodeSubmessageData()
					if err != nil {
						t.Fatal(err)
					}
					if status, ok := remaining[d.CallID]; !ok || b.Status != status {
						t.Fatalf("untruthful call block: %+v %+v", b, d)
					}
					delete(remaining, d.CallID)
					live, err := streamed[b.ID].DecodeSubmessageData()
					if err != nil {
						t.Fatal(err)
					}
					if b.Status != streamed[b.ID].Status || d.Error != live.Error || d.Output != live.Output {
						t.Fatalf("stream/reload disagree: %+v %+v", b, streamed[b.ID])
					}
					if d.CallID == "last" && (!strings.Contains(d.Error, "not executed") || b.Status != want) {
						t.Fatalf("unexecuted outcome: %+v %+v", b, d)
					}
				}
				if len(remaining) != 0 {
					t.Fatalf("missing call blocks: %v", remaining)
				}
				next = true
				f.wait(t, f.send(t, "next message"))
			})
		})
	}
}
