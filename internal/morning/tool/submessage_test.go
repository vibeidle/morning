package tool

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"testing"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

type submessageSource struct {
	senderMessages
	block model.Submessage
}

func (s *submessageSource) ListSubmessages(context.Context, base.ChannelID, model.SubmessageQuery) (model.SubmessagePage, error) {
	return model.SubmessagePage{Items: []model.Submessage{s.block}}, nil
}
func (s *submessageSource) EstimateSessionMessages(context.Context, base.ChannelID, model.MessageEstimateQuery) (model.MessageEstimateResult, error) {
	return model.MessageEstimateResult{}, nil
}

func (s *submessageSource) GetMessageContext(_ context.Context, _ string, _ string, messageID string, before, after int) (model.MessageContext, error) {
	target := model.Message{ID: messageID, Content: "target"}
	items := []model.Message{}
	if before > 0 {
		items = append(items, model.Message{ID: "m_before", Content: "before"})
	}
	items = append(items, target)
	if after > 0 {
		items = append(items, model.Message{ID: "m_after", Content: "after"})
	}
	return model.MessageContext{Target: target, Items: items}, nil
}
func (s *submessageSource) SearchMessages(context.Context, model.MessageSearchQuery) (model.MessageSearchResult, error) {
	return model.MessageSearchResult{}, nil
}

func TestSubmessageJSONFields(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ch, err := store.EnsureChannel(t.Context(), "test", "submessage-json")
		if err != nil {
			t.Fatal(err)
		}
		source := &submessageSource{channel: ch, block: model.Submessage{ID: "block", Type: "text", Status: "succeeded"}}
		accounts := &testAccounts{user: auth.Principal{Subject: "key", Kind: auth.APIKey, APIKeyID: "key", ChannelPermissions: []base.ChannelPermission{{ChannelID: string(ch.ID), ReadOnly: true}}}}
		op := entryByID(t, MessageEntries(accounts, source), "message.read")
		ctx := WithAccess(t.Context(), Access{Subject: "key", Sessions: []model.SessionRef{{ChannelID: ch.ID, SessionID: "room"}}})
		in := []byte(`{"channelID":"` + string(ch.ID) + `","sessionID":"room","messageID":"message","submessages":true}`)
		for _, value := range []string{"", "null", `[]`, `{}`} {
			var field sqltype.JSON
			if value != "" {
				field, err = sqltype.ParseJSON([]byte(value))
				if err != nil {
					t.Fatal(err)
				}
			}
			source.block.Media = field
			source.block.Mentions = field
			source.block.Data = field
			source.block.Payload = field
			output, err := op.Execute(ctx, agenttool.ResolvedTool{}, in)
			if err != nil {
				t.Fatal(err)
			}
			var out struct {
				Items []map[string]jsontext.Value `json:"items"`
			}
			if err := json.Unmarshal([]byte(output), &out); err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{"media", "mentions", "data", "payload"} {
				got, present := out.Items[0][key]
				if value == "" || value == "null" {
					if present {
						t.Fatalf("absent %s must be omitted: %s", key, output)
					}
				} else if string(got) != value {
					t.Fatalf("%s changed JSON type: %s", key, output)
				}
			}
		}
	})
}

type windowSource struct {
	submessageSource
	messages []model.Message
	queries  []model.MessageQuery
}

func (s *windowSource) ListMessages(_ context.Context, _ base.ChannelID, q model.MessageQuery) (model.MessagePage, error) {
	s.queries = append(s.queries, q)
	return model.MessagePage{Items: s.messages}, nil
}

func TestMessageReadStartEndMaterialMode(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ch, err := store.EnsureChannel(t.Context(), "test", "message-window")
		if err != nil {
			t.Fatal(err)
		}
		at := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
		source := &windowSource{
			channel:  ch,
			messages: []model.Message{{ChannelID: ch.ID, SessionID: "room", ID: "m1", Type: base.MessageTypeText, Content: "hello", Time: at}},
		}
		accounts := &testAccounts{user: auth.Principal{Subject: "key", Kind: auth.APIKey, APIKeyID: "key", ChannelPermissions: []base.ChannelPermission{{ChannelID: string(ch.ID), ReadOnly: true}}}}
		op := entryByID(t, MessageEntries(accounts, source), "message.read")
		ctx := WithAccess(t.Context(), Access{Subject: "key", Sessions: []model.SessionRef{{ChannelID: ch.ID, SessionID: "room"}}})

		windowIn := []byte(`{"channelID":"` + string(ch.ID) + `","sessionID":"room","start":"2026-03-01T00:00:00Z","end":"2026-03-02T00:00:00Z"}`)
		output, err := op.Execute(ctx, agenttool.ResolvedTool{}, windowIn)
		if err != nil {
			t.Fatal(err)
		}
		var material struct {
			Status     string `json:"status"`
			Transcript string `json:"transcript"`
			Count      int    `json:"count"`
		}
		if err := json.Unmarshal([]byte(output), &material); err != nil {
			t.Fatal(err)
		}
		if material.Status != "read" || material.Count != 1 || !strings.Contains(material.Transcript, "m1") {
			t.Fatalf("start/end without paging must route to material window: output=%s", output)
		}

		for _, tc := range []struct {
			name  string
			extra string
			check func(t *testing.T, q model.MessageQuery)
		}{
			{
				name:  "limit",
				extra: `,"end":"2026-03-02T00:00:00Z","limit":10`,
				check: func(t *testing.T, q model.MessageQuery) {
					if q.Limit != 10 || q.Start == "" || q.End == "" {
						t.Fatalf("limit query = %+v", q)
					}
				},
			},
			{
				name:  "after",
				extra: `,"end":"2026-03-02T00:00:00Z","after":"cur-after"`,
				check: func(t *testing.T, q model.MessageQuery) {
					if q.After != "cur-after" || q.Start == "" || q.End == "" {
						t.Fatalf("after query = %+v", q)
					}
				},
			},
			{
				name:  "before",
				extra: `,"end":"2026-03-02T00:00:00Z","before":"END"`,
				check: func(t *testing.T, q model.MessageQuery) {
					if q.Before != "END" || q.Start == "" || q.End == "" {
						t.Fatalf("before query = %+v", q)
					}
				},
			},
			{
				name:  "keyword",
				extra: `,"end":"2026-03-02T00:00:00Z","keyword":"hello"`,
				check: func(t *testing.T, q model.MessageQuery) {
					if q.Keyword != "hello" || q.Start == "" || q.End == "" {
						t.Fatalf("keyword query = %+v", q)
					}
				},
			},
			{
				name:  "senderID",
				extra: `,"end":"2026-03-02T00:00:00Z","senderID":"u1"`,
				check: func(t *testing.T, q model.MessageQuery) {
					if q.SenderID != "u1" || q.Start == "" || q.End == "" {
						t.Fatalf("senderID query = %+v", q)
					}
				},
			},
			{
				name:  "subsessionID",
				extra: `,"end":"2026-03-02T00:00:00Z","subsessionID":"thread-1"`,
				check: func(t *testing.T, q model.MessageQuery) {
					if q.SubsessionID != "thread-1" || q.Start == "" || q.End == "" {
						t.Fatalf("subsessionID query = %+v", q)
					}
				},
			},
			{
				name:  "start_only",
				extra: ``,
				check: func(t *testing.T, q model.MessageQuery) {
					if q.Start == "" || q.End != "" {
						t.Fatalf("start-only query = %+v", q)
					}
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				source.queries = nil
				raw := []byte(`{"channelID":"` + string(ch.ID) + `","sessionID":"room","start":"2026-03-01T00:00:00Z"` + tc.extra + `}`)
				pagedOut, err := op.Execute(ctx, agenttool.ResolvedTool{}, raw)
				if err != nil {
					t.Fatal(err)
				}
				var page struct {
					Status     string `json:"status"`
					Transcript string `json:"transcript"`
					Count      int    `json:"count"`
				}
				if err := json.Unmarshal([]byte(pagedOut), &page); err != nil {
					t.Fatal(err)
				}
				if page.Status != "" || page.Count != 1 || !strings.Contains(page.Transcript, "m1") {
					t.Fatalf("%s must keep paginated list mode: %s", tc.name, pagedOut)
				}
				if len(source.queries) != 1 {
					t.Fatalf("%s queries = %d, want 1", tc.name, len(source.queries))
				}
				tc.check(t, source.queries[0])
			})
		}
	})
}

func TestMessageReadOptionalContextWindow(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ch, err := store.EnsureChannel(t.Context(), "test", "message-context")
		if err != nil {
			t.Fatal(err)
		}
		source := &submessageSource{channel: ch}
		accounts := &testAccounts{user: auth.Principal{Subject: "key", Kind: auth.APIKey, APIKeyID: "key", ChannelPermissions: []base.ChannelPermission{{ChannelID: string(ch.ID), ReadOnly: true}}}}
		op := entryByID(t, MessageEntries(accounts, source), "message.read")
		ctx := WithAccess(t.Context(), Access{Subject: "key", Sessions: []model.SessionRef{{ChannelID: ch.ID, SessionID: "room"}}})

		singleOut, err := op.Execute(ctx, agenttool.ResolvedTool{}, []byte(`{"channelID":"`+string(ch.ID)+`","sessionID":"room","messageID":"m5"}`))
		if err != nil {
			t.Fatalf("single read: %v", err)
		}
		var single map[string]any
		if err := json.Unmarshal([]byte(singleOut), &single); err != nil {
			t.Fatal(err)
		}
		if _, hasItems := single["items"]; hasItems {
			t.Fatalf("single message read must not wrap in items: %s", singleOut)
		}

		ctxOut, err := op.Execute(ctx, agenttool.ResolvedTool{}, []byte(`{"channelID":"`+string(ch.ID)+`","sessionID":"room","messageID":"m5","contextBefore":2,"contextAfter":2}`))
		if err != nil {
			t.Fatalf("context read: %v", err)
		}
		var ctxTr struct {
			TargetID   string `json:"targetID"`
			Transcript string `json:"transcript"`
			Count      int    `json:"count"`
		}
		if err := json.Unmarshal([]byte(ctxOut), &ctxTr); err != nil {
			t.Fatal(err)
		}
		if ctxTr.TargetID != "m5" || ctxTr.Count != 3 || !strings.Contains(ctxTr.Transcript, "m_before") || !strings.Contains(ctxTr.Transcript, "m5") || !strings.Contains(ctxTr.Transcript, "m_after") {
			t.Fatalf("unexpected default context transcript output: %+v (%s)", ctxTr, ctxOut)
		}

		ctxJSONOut, err := op.Execute(ctx, agenttool.ResolvedTool{}, []byte(`{"channelID":"`+string(ch.ID)+`","sessionID":"room","messageID":"m5","contextBefore":2,"contextAfter":2,"format":"json"}`))
		if err != nil {
			t.Fatalf("context read json: %v", err)
		}
		var ctxRes struct {
			Target messageOutput   `json:"target"`
			Items  []messageOutput `json:"items"`
		}
		if err := json.Unmarshal([]byte(ctxJSONOut), &ctxRes); err != nil {
			t.Fatal(err)
		}
		if ctxRes.Target.ID != "m5" || len(ctxRes.Items) != 3 || ctxRes.Items[0].ID != "m_before" || ctxRes.Items[1].ID != "m5" || ctxRes.Items[2].ID != "m_after" {
			t.Fatalf("unexpected context json output: %+v (%s)", ctxRes, ctxJSONOut)
		}
	})
}
