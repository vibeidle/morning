package task

import (
	"context"
	"encoding/json/jsontext"
	"sync/atomic"
	"testing"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	"github.com/vibeidle/morning/internal/script"
	"github.com/vibeidle/morning/pkg/errors"

	"github.com/vibeidle/morning/internal/base/auth"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// activeHistoryAccounts returns a valid account for execution paths that do not validate account status.
type activeHistoryAccounts struct{}

func (activeHistoryAccounts) Get(context.Context, string) (*auth.Principal, error) {
	return &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}, nil
}

type historyModelFunc func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error)

func (f historyModelFunc) Generate(ctx context.Context, r llm.Request, e func(llm.Event) error) (llm.Response, error) {
	return f(ctx, r, e)
}

func onlySender(t *testing.T, _ *db.Store, channel base.ChannelID, sender string) sqltype.JSON {
	t.Helper()
	senderURI := uri.FormatIdentityURI(string(channel), model.IdentityKindContact, sender)
	raw, err := sqltype.EncodeJSON(model.SenderSelection{Allow: []string{senderURI}, Deny: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func fixtureAgents(t *testing.T, h *database.Handle) *agent.Service {
	t.Helper()
	s := agent.NewService(agentdb.New(h))
	t.Cleanup(s.Close)
	return s
}
func originFixture(t *testing.T, h *database.Handle, store *db.Store) (*Service, *recordingPublisher) {
	p := &recordingPublisher{}
	return windowFixture(t, h, store, emptyChannels{}, nil, p), p
}

// fixtureFunctions isolates admission, scheduling and authorization from method business logic.
type fixtureFunctions struct {
	calls            atomic.Int64
	reached, release chan struct{}
}

func testFunctionAction() *model.AutomationAction {
	return &model.AutomationAction{Kind: "tool", Tool: "fixture.run", Input: jsontext.Value(`{}`)}
}
func (*fixtureFunctions) BindDestinations(context.Context, *db.WorkspaceTx, *model.RunConfig) error {
	return nil
}
func (*fixtureFunctions) AcceptAction(_ context.Context, name string, input jsontext.Value, _ ...model.PluginActionBindings) (model.PluginSnapshot, error) {
	if name != "fixture.run" {
		return model.PluginSnapshot{}, errors.ErrNotFound
	}
	if len(input) == 0 {
		input = jsontext.Value(`{}`)
	}
	return model.PluginSnapshot{Name: name, Arguments: input, Tool: model.PluginTool{Coalesce: "latest"}}, nil
}
func (*fixtureFunctions) Check(context.Context, model.PluginSnapshot) error { return nil }
func (f *fixtureFunctions) BindAction(ctx context.Context, name string, input jsontext.Value, _ ...*model.BoundAutomationAction) (model.PluginSnapshot, error) {
	return f.AcceptAction(ctx, name, input)
}
func (f *fixtureFunctions) RunAccepted(ctx context.Context, _ *model.PluginSnapshot, _ *model.InvocationInput) (script.Result, error) {
	if f.calls.Add(1) == 1 && f.reached != nil {
		close(f.reached)
		select {
		case <-ctx.Done():
			return script.Result{}, ctx.Err()
		case <-f.release:
		}
	}
	return script.Result{Output: jsontext.Value(`{"text":"function complete"}`)}, nil
}
func blockingFunction() *fixtureFunctions {
	return &fixtureFunctions{reached: make(chan struct{}), release: make(chan struct{})}
}

func originTask(t *testing.T, store *db.Store, channelID base.ChannelID) model.Automation {
	row := windowAutomation(t, store, channelID, 0)
	if err := store.UpdateAutomation(t.Context(), row.ID, map[string]any{"trigger": "manual"}); err != nil {
		t.Fatal(err)
	}
	row.Trigger = "manual"
	return row
}

func retryChannel(t *testing.T, store *db.Store, name string) base.ChannelID {
	t.Helper()
	v, err := store.EnsureChannel(t.Context(), "test", name)
	if err != nil {
		t.Fatal(err)
	}
	return v.ID
}
