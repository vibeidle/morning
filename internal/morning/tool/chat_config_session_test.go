package tool

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"testing"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/model"
)

type spyChatConfig struct {
	stubChatConfig
	lastCreateName string
	lastCreateOpts []model.ChatSessionUpdate
	lastUpdateID   string
	lastUpdate     model.ChatSessionUpdate
	lastChanges    model.ChatChanges
}

func (s *spyChatConfig) CreateSession(_ context.Context, _, name string, opts ...model.ChatSessionUpdate) (model.ChatSession, error) {
	s.lastCreateName = name
	s.lastCreateOpts = opts
	out := model.ChatSession{ID: "sess_1", Name: name}
	for _, o := range opts {
		if o.ModelID != nil {
			out.ModelID = *o.ModelID
		}
		if o.Reasoning != nil {
			out.Reasoning = *o.Reasoning
		}
		if o.FastMode != nil {
			out.FastMode = *o.FastMode
		}
	}
	return out, nil
}

func (s *spyChatConfig) UpdateSession(_ context.Context, _, id string, u model.ChatSessionUpdate) (model.ChatSession, error) {
	s.lastUpdateID = id
	s.lastUpdate = u
	out := model.ChatSession{ID: id}
	if u.Name != nil {
		out.Name = *u.Name
	}
	if u.ModelID != nil {
		out.ModelID = *u.ModelID
	}
	if u.Reasoning != nil {
		out.Reasoning = *u.Reasoning
	}
	if u.FastMode != nil {
		out.FastMode = *u.FastMode
	}
	return out, nil
}

func (s *spyChatConfig) UpdateConfig(_ context.Context, _ string, c model.ChatChanges) (model.ChatConfig, error) {
	s.lastChanges = c
	out := model.ChatConfig{}
	if c.ModelID != nil {
		out.ModelID = *c.ModelID
	}
	if c.Reasoning != nil {
		out.Reasoning = *c.Reasoning
	}
	if c.FastMode != nil {
		out.FastMode = *c.FastMode
	}
	return out, nil
}

type staticAdminAccounts struct{}

func (staticAdminAccounts) Get(context.Context, string) (*auth.Principal, error) {
	return &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin}, nil
}

func TestChatToolSessionAndConfigExtendedFields(t *testing.T) {
	t.Parallel()

	spy := &spyChatConfig{}
	entries := ChatEntries(staticAdminAccounts{}, spy)
	reg, err := agenttool.NewRegistry(entries)
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithAccess(context.Background(), Access{Subject: auth.LocalAdmin, Management: true})

	execTool := func(id, args string) (string, error) {
		resolved, err := reg.Resolve(id, id, "", "", nil)
		if err != nil {
			t.Fatalf("resolve %s: %v", id, err)
		}
		return reg.Execute(ctx, resolved, jsontext.Value(args), true, false)
	}

	out, err := execTool("chat.session", `{"op":"create","name":"Plan","modelID":"gpt-6-sol","reasoning":"xhigh","fastMode":true}`)
	if err != nil {
		t.Fatalf("chat.session create: %v", err)
	}
	var created chatSessionOutput
	if err := json.Unmarshal([]byte(out), &created); err != nil || created.ModelID != "gpt-6-sol" || created.Reasoning != "xhigh" || !created.FastMode {
		t.Fatalf("created = %+v err=%v", created, err)
	}

	_, err = execTool("chat.session", `{"op":"update","sessionID":"sess_1","reasoning":"max","fastMode":false}`)
	if err != nil {
		t.Fatalf("chat.session update without name: %v", err)
	}
	if spy.lastUpdateID != "sess_1" || spy.lastUpdate.Name != nil || spy.lastUpdate.Reasoning == nil || *spy.lastUpdate.Reasoning != "max" || spy.lastUpdate.FastMode == nil || *spy.lastUpdate.FastMode {
		t.Fatalf("unexpected update call: id=%q update=%+v", spy.lastUpdateID, spy.lastUpdate)
	}

	if _, err := execTool("chat.session", `{"op":"update","sessionID":"sess_1"}`); err == nil {
		t.Fatal("expected error for chat.session update with no fields")
	}

	if _, err := execTool("chat.session", `{"op":"cancel","sessionID":"sess_1","fastMode":true}`); err == nil {
		t.Fatal("expected error for chat.session cancel with fastMode")
	}

	if _, err := execTool("chat.config", `{"reasoning":"minimal","fastMode":true}`); err != nil {
		t.Fatalf("chat.config minimal+fastMode: %v", err)
	}
	if spy.lastChanges.Reasoning == nil || *spy.lastChanges.Reasoning != "minimal" || spy.lastChanges.FastMode == nil || !*spy.lastChanges.FastMode {
		t.Fatalf("unexpected chat.config changes: %+v", spy.lastChanges)
	}
	if _, err := execTool("chat.config", `{"reasoning":"ultra"}`); err == nil {
		t.Fatal("expected error for chat.config reasoning=ultra")
	}
	if _, err := execTool("chat.config", `{"maxSteps":200}`); err != nil {
		t.Fatalf("chat.config maxSteps=200: %v", err)
	}
	if spy.lastChanges.MaxSteps == nil || *spy.lastChanges.MaxSteps != 200 {
		t.Fatalf("unexpected chat.config maxSteps: %+v", spy.lastChanges.MaxSteps)
	}
	if _, err := execTool("chat.config", `{"maxSteps":257}`); err == nil {
		t.Fatal("expected error for chat.config maxSteps=257")
	}

	defs := map[string]string{}
	for _, e := range entries {
		defs[e.Definition.ID] = e.Definition.Description
	}
	if desc := defs["chat.config"]; !strings.Contains(desc, "modelID, reasoning") || !strings.Contains(desc, "without changing already-snapshotted sessions") || !strings.Contains(desc, "recentMessages, maxSteps and timeoutSeconds") || !strings.Contains(desc, "subsequent turns") {
		t.Fatalf("chat.config description must distinguish new-session defaults from instance runtime budgets for subsequent turns, got: %q", desc)
	}
	if desc := defs["chat.list"]; !strings.Contains(desc, "defaults for new sessions") || !strings.Contains(desc, "runtime budgets for subsequent turns") {
		t.Fatalf("chat.list kind=config description must distinguish new-session defaults from runtime budgets, got: %q", desc)
	}
}
