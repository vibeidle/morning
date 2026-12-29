package tool

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/errors"
)

type taskTestAccounts struct{}

func (taskTestAccounts) Get(context.Context, string) (*auth.Principal, error) {
	return &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}, nil
}

type taskTestTasks struct {
	created int
	changes []model.AutomationChanges
}

func (t *taskTestTasks) Create(_ context.Context, _ string, changes model.AutomationChanges) (model.Automation, error) {
	t.created++
	t.changes = append(t.changes, changes)
	return model.Automation{ID: base.NewTaskID()}, nil
}

func (t *taskTestTasks) Upsert(_ context.Context, _ string, changes model.AutomationChanges) (model.Automation, error) {
	t.created++
	t.changes = append(t.changes, changes)
	return model.Automation{ID: base.NewTaskID()}, nil
}

func (*taskTestTasks) Get(context.Context, string, base.TaskID) (model.Automation, error) {
	return model.Automation{}, errors.ErrNotFound
}

func (*taskTestTasks) List(context.Context, string, model.Page) ([]model.Automation, error) {
	return nil, nil
}

func (*taskTestTasks) Update(context.Context, string, base.TaskID, model.AutomationChanges) (model.Automation, error) {
	return model.Automation{}, errors.ErrNotFound
}

func (*taskTestTasks) Delete(context.Context, string, base.TaskID) error {
	return errors.ErrNotFound
}

func (*taskTestTasks) Sessions(context.Context, string, base.TaskID) ([]model.AutomationSessionState, error) {
	return nil, errors.ErrNotFound
}

func (*taskTestTasks) Start(context.Context, string, base.TaskID) (execution.Run, error) {
	return execution.Run{}, errors.ErrNotFound
}

func (*taskTestTasks) ResetCircuit(context.Context, string, base.TaskID) (model.Automation, error) {
	return model.Automation{}, errors.ErrNotFound
}

func (*taskTestTasks) Trial(context.Context, string, base.TaskID, model.TrialInput) (model.TrialResult, error) {
	return model.TrialResult{}, errors.ErrNotFound
}

func (*taskTestTasks) ContinueRun(context.Context, string, model.RunOrigin, base.RunID, model.ContinueRunInput) (execution.Run, error) {
	return execution.Run{}, errors.ErrNotFound
}

func TestCreateTaskForwardsInstalledAction(t *testing.T) {
	t.Parallel()
	tasks := &taskTestTasks{}
	for _, entry := range AutomationEntries(taskTestAccounts{}, tasks, nil) {
		if entry.Definition.ID != "automation.save" {
			continue
		}
		ctx := WithAccess(t.Context(), Access{Subject: auth.LocalAdmin, Management: true, ReplyTo: model.SessionRef{ChannelID: base.NewChannelID(), SessionID: "chat-room"}})
		const fields = `"op":"create","name":"Fixture","action":{"kind":"tool","tool":"local-fixture.run","input":{"source":"chat"}}`
		if _, err := entry.Execute(ctx, agenttool.ResolvedTool{}, jsontext.Value(`{`+fields+`}`)); err != nil {
			t.Fatal(err)
		}
		if len(tasks.changes) != 1 || tasks.changes[0].Action == nil || tasks.changes[0].Action.Tool != "local-fixture.run" || string(tasks.changes[0].Action.Input) != `{"source":"chat"}` {
			t.Fatalf("Automation action not saved: %+v", tasks.changes)
		}
		if _, err := entry.Execute(ctx, agenttool.ResolvedTool{}, jsontext.Value(`{`+fields+`,"fixtureUnknown":true}`)); !errors.Is(err, errors.ErrInvalidArgument) || len(tasks.changes) != 1 {
			t.Fatalf("unknown automation.save field: %v, %d writes", err, len(tasks.changes))
		}
		return
	}
	t.Fatal("missing automation.save declaration")
}

// TestChatOriginFreezesChatSession verifies this contract: Chat freezes the initiating user, Chat session, and Agent session in the origin when starting a Run.
func TestChatOriginFreezesChatSession(t *testing.T) {
	t.Parallel()
	ref := model.SessionRef{ChannelID: base.NewChannelID(), SessionID: "chat-room"}
	access := Access{Subject: auth.LocalAdmin, Management: true, ExecutionID: "agent-session", ReplyTo: ref}
	origin := chatOrigin(access)
	want := model.RunOrigin{Kind: model.RunOriginChat, Subject: access.Subject, ChannelID: ref.ChannelID, SessionID: ref.SessionID, AgentSessionID: "agent-session"}
	if origin != want {
		t.Fatalf("chat origin = %+v, want %+v", origin, want)
	}
	selected := chatOrigin(Access{Subject: access.Subject, Management: true, Sessions: []model.SessionRef{ref}})
	if selected.ChannelID != ref.ChannelID || selected.SessionID != ref.SessionID || selected.Subject != access.Subject {
		t.Fatalf("chat origin did not fall back to the selected session: %+v", selected)
	}
}

func TestRunManageSchemaMaxStepsBounds(t *testing.T) {
	t.Parallel()
	for _, entry := range AutomationEntries(taskTestAccounts{}, &taskTestTasks{}, nil) {
		if entry.Definition.ID != "run.manage" {
			continue
		}
		var schema struct {
			Properties struct {
				MaxSteps struct {
					Type    string `json:"type"`
					Minimum *int   `json:"minimum"`
					Maximum *int   `json:"maximum"`
				} `json:"maxSteps"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(entry.Definition.InputSchema, &schema); err != nil {
			t.Fatalf("unmarshal run.manage schema: %v (%s)", err, entry.Definition.InputSchema)
		}
		ms := schema.Properties.MaxSteps
		if ms.Type != "integer" || ms.Minimum == nil || *ms.Minimum != 0 || ms.Maximum == nil || *ms.Maximum != 256 {
			t.Fatalf("run.manage maxSteps schema = %+v, want integer [0, 256]", ms)
		}
		return
	}
	t.Fatal("missing run.manage declaration")
}
