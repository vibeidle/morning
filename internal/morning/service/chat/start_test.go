package chat

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"

	"github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/admin"
	"github.com/vibeidle/morning/internal/morning/service/apikey"
	"github.com/vibeidle/morning/internal/morning/service/outbox"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type missingSettings struct{}

func TestDefaultConfigUsesDiscovery(t *testing.T) {
	t.Parallel()
	s := &Service{settings: missingSettings{}}
	cfg, err := s.Config(t.Context())
	if err != nil || cfg != (model.ChatConfig{PermissionMode: model.ChatPermissionStandard}) {
		t.Fatalf("unexpected default configuration: %+v %v", cfg, err)
	}
	if !slices.Equal(model.ChatTools, []base.ToolID{"search", "call", "execute", "ask_user"}) {
		t.Fatalf("frozen Chat tools changed: %v", model.ChatTools)
	}
	s.settings = turnSettings{raw: `{"skillIDs":["deleted-or-broken-skill"],"maxSteps":3}`}
	cfg, err = s.Config(t.Context())
	if err != nil || cfg.MaxSteps != 3 {
		t.Fatalf("a saved legacy selection must not break reading the configuration: %+v %v", cfg, err)
	}
}

func (missingSettings) Get(context.Context, string) (string, error)       { return "", errors.ErrNotFound }
func (missingSettings) Set(context.Context, string, string, string) error { return nil }

type unavailableModels struct{}

func (unavailableModels) ResolveModel(context.Context, model.ModelSelectOptions) (llm.ResolvedModel, error) {
	return llm.ResolvedModel{}, errors.ErrNotFound.New("No enabled provider can run this model")
}
func (unavailableModels) ValidateModelRef(_ context.Context, ref, reasoning string, _ llm.Requirements) error {
	if !llm.ValidReasoning(reasoning) {
		return errors.ErrInvalidArgument.New("Reasoning must be empty, off, minimal, low, medium, high, xhigh or max")
	}
	if ref != "" {
		return errors.ErrNotFound.New("No enabled provider can run this model")
	}
	return nil
}
func (unavailableModels) IsResolvedAvailable(context.Context, llm.ResolvedModel, llm.Requirements) (bool, error) {
	return false, nil
}
func (unavailableModels) Skill(context.Context, base.SkillID) (model.Skill, error) {
	return model.Skill{}, errors.ErrNotFound
}
func (unavailableModels) ResolveTool(context.Context, base.ToolID) (tool.ResolvedTool, error) {
	return tool.ResolvedTool{}, nil
}

func TestStartWithoutModelLeavesNoSession(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := &Service{store: store, settings: missingSettings{}, accounts: &compactionAccounts{active: true}, resources: unavailableModels{}}
		content := model.OutboxContentItem{Type: base.MessageTypeText, Content: "Hi"}
		for range 3 {
			if _, err := s.Start(t.Context(), auth.LocalAdmin, model.SessionRef{}, content, nil); !errors.Is(err, errors.ErrNotFound) {
				t.Fatal("start must report the model selection failure", err)
			}
		}
		page, err := store.ChatSessions(t.Context(), "", "", "", 100)
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Items) != 0 {
			t.Fatalf("failed starts left %d empty sessions", len(page.Items))
		}
	})
}

// draftOnlyChannels backs the outbox domain for tests that only draft; it never reaches a Channel.
type draftOnlyChannels struct{}

func (draftOnlyChannels) GetChannel(context.Context, string) (model.Channel, error) {
	return model.Channel{}, errors.ErrUnavailable
}
func (draftOnlyChannels) SearchTools(context.Context, base.ChannelID, string) ([]model.ChannelTool, error) {
	return nil, nil
}
func (draftOnlyChannels) CallTool(context.Context, model.ToolInvocation, func(model.ToolFrame) error) (jsontext.Value, error) {
	return nil, errors.ErrUnavailable
}
func (draftOnlyChannels) ToolTimeoutMax() time.Duration { return time.Minute }
func (draftOnlyChannels) SendMessage(context.Context, model.DirectSend) (jsontext.Value, error) {
	return nil, errors.ErrUnavailable
}

func TestManagementChatDraft(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		target, err := store.EnsureChannel(ctx, "test", "draft-target")
		if err != nil {
			t.Fatal(err)
		}
		args := jsontext.Value(`{"to":[{"channelID":"` + string(target.ID) + `","sessionID":"room"}],"candidates":[{"contents":[{"type":"text","content":"hello"}]}],"reason":"review reply"}`)
		fixture := newTurnFixture(t, store, handle, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			last := req.Messages[len(req.Messages)-1]
			if last.Role == llm.RoleTool {
				return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, last.Text())}, nil
			}
			return toolCallsResponse(catalogCall("draft", "outbox.draft", args)), nil
		})
		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "test-admin-key", "")
		if err != nil {
			t.Fatal(err)
		}
		key, err := keys.Create(ctx, &model.APIKey{Name: "ordinary", AllChannels: true})
		if err != nil {
			t.Fatal(err)
		}
		drafts := outbox.New(store, nil, time.Second, nil)
		fixture.service.accounts = accounts
		fixture.service.settings = turnSettings{`{}`}
		if err := fixture.service.tools.Register(morningtool.OutboxEntries(accounts, drafts, draftOnlyChannels{})...); err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.service.Start(ctx, string(key.ID), fixture.ref, model.OutboxContentItem{Type: "text", Content: "Draft a reply"}, nil); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("ordinary key started management Chat: %v", err)
		}
		propose, err := fixture.service.resources.ResolveTool(ctx, "outbox.draft")
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			identity morningtool.Access
			want     error
		}{
			{morningtool.Access{Management: true, Subject: string(key.ID)}, errors.ErrPermissionDenied},
			{morningtool.Access{Management: true}, errors.ErrUnauthenticated},
		} {
			if _, err := fixture.service.tools.Execute(morningtool.WithAccess(ctx, tc.identity), propose, args, true, false); !errors.Is(err, tc.want) {
				t.Fatalf("outbox.draft for %+v: got %v, want %v", tc.identity, err, tc.want)
			}
		}
		if _, total, err := drafts.ListTasks(ctx, model.OutboxFilter{}); err != nil || total != 0 {
			t.Fatalf("Outbox after rejected calls: %d tasks, %v", total, err)
		}
		turn := fixture.send(t, "Draft a reply")
		fixture.wait(t, turn)
		reply, err := fixture.service.Message(ctx, turn.SessionID, turn.MessageID)
		if err != nil {
			t.Fatal(err)
		}
		var result struct {
			OutboxID string `json:"outboxID"`
			Status   string `json:"status"`
		}
		if err := json.Unmarshal([]byte(reply.Content), &result); err != nil || result.Status != model.OutboxStatusDraft {
			t.Fatalf("draft receipt = %q, %v", reply.Content, err)
		}
		draft, err := drafts.GetTask(ctx, result.OutboxID)
		if err != nil || draft.Status != model.OutboxStatusDraft || draft.AuthorKind != model.OutboxAuthorChatTurn || draft.AuthorID != string(turn.AgentSessionID) || draft.Reason != "review reply" {
			t.Fatalf("turn %s draft = %+v, %v", turn.AgentSessionID, draft, err)
		}
	})
}
