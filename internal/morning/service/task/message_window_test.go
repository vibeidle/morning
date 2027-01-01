package task

import (
	"context"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/workflow"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// windowSource is a controllable in-memory source, filtering by query time range and returning only the latest page.
type windowSource struct {
	messages   []model.Message
	getMessage func(context.Context, string) (model.Message, error)
}

func (s windowSource) GetMessage(ctx context.Context, channelID base.ChannelID, sessionID, id string) (model.Message, error) {
	if s.getMessage != nil {
		return s.getMessage(ctx, id)
	}
	for _, m := range s.messages {
		if m.ChannelID == channelID && m.SessionID == sessionID && m.ID == id {
			return m, nil
		}
	}
	return model.Message{}, errors.ErrNotFound
}

func (windowSource) GetSessionReadOnly(context.Context, base.ChannelID, string) (model.Session, bool, error) {
	return model.Session{}, false, nil
}

func (windowSource) ListSessions(context.Context, base.ChannelID, string, string, string, int) (model.SessionPage, error) {
	return model.SessionPage{}, nil
}

func (windowSource) Tools(context.Context, base.ChannelID) ([]model.ChannelTool, bool, string, error) {
	return nil, false, "", nil
}

func (s windowSource) ListMessages(_ context.Context, channelID base.ChannelID, q model.MessageQuery) (model.MessagePage, error) {
	items := []model.Message{}
	for _, m := range s.messages {
		if m.ChannelID != channelID || m.SessionID != q.SessionID {
			continue
		}
		if q.Start != "" {
			start, err := time.Parse(time.RFC3339Nano, q.Start)
			if err != nil {
				return model.MessagePage{}, err
			}
			if m.Time.Before(start) {
				continue
			}
		}
		if q.End != "" {
			end, err := time.Parse(time.RFC3339Nano, q.End)
			if err != nil {
				return model.MessagePage{}, err
			}
			if !m.Time.Before(end) {
				continue
			}
		}
		items = append(items, m)
	}
	if limit := max(q.Limit, 1); len(items) > limit {
		items = items[len(items)-limit:]
	}
	return model.MessagePage{Items: items}, nil
}

// windowFixture builds the environment for message windows, external execution, and skip records.
func windowFixture(t *testing.T, handle *database.Handle, store *db.Store, channels Channels, functions InstalledFunctions, publisher Publisher) *Service {
	t.Helper()
	ctx := t.Context()
	records := workflowdb.New(handle)

	engine, err := workflow.New(ctx, records, 4, 2, func(err error) { t.Error(err) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engine.Close)
	service := New(store, activeHistoryAccounts{}, channels, engine, records, publisher, 1800)
	if functions == nil {
		functions = &fixtureFunctions{}
	}
	service.SetInstalledFunctions(functions)
	t.Cleanup(service.Close)
	return service
}

// windowAutomation creates message-triggered configuration.
func windowAutomation(t *testing.T, store *db.Store, channelID base.ChannelID, _ int64) model.Automation {
	t.Helper()
	ctx := t.Context()
	rules, err := sqltype.EncodeJSON([]model.SessionRules{{ChannelID: channelID, SessionIDs: []string{"room"}}})
	if err != nil {
		t.Fatal(err)
	}
	filters, err := sqltype.EncodeJSON([]model.MessageFilter{})
	if err != nil {
		t.Fatal(err)
	}
	action, err := sqltype.EncodeJSON(testFunctionAction())
	if err != nil {
		t.Fatal(err)
	}
	row := model.Automation{Action: action, ID: base.NewTaskID(), Subject: auth.LocalAdmin, Name: "window", Enabled: true, Trigger: "message", SessionRules: rules, MessageFilters: filters, Events: sqltype.StringList{}, PermissionMode: model.ChatPermissionStandard}
	if err := store.CreateAutomation(ctx, &row); err != nil {
		t.Fatal(err)
	}
	return row
}

// messageRuns returns admitted message-source Runs for this Automation, ordered by ascending start time.
func messageRuns(t *testing.T, service *Service, id base.TaskID) []execution.Run {
	t.Helper()
	rows, err := service.records.Runs(t.Context(), execution.RunFilter{AutomationID: string(id), OriginKinds: []string{model.RunOriginMessage}}, "", "", 100)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// runConfig decodes a saved Run's frozen configuration.
func runConfig(t *testing.T, service *Service, run execution.Run) model.RunConfig {
	t.Helper()
	saved, err := service.records.Run(t.Context(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := saved.Config.Decode[model.RunConfig]()
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}
