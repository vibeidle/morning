package task

import (
	"context"
	"database/sql"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/script"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// rpaSource is a tool-only Channel: it declares one custom tool and neither session.list nor message reads.
// It records every call morning makes so tests can prove event admission never enumerates sessions.
type rpaSource struct {
	mu    sync.Mutex
	calls []string
}

func (*rpaSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "rpa", AccountID: "rpa-runner"}, nil
}

func (*rpaSource) ToolSpecs() []channelclient.ToolSpec {
	return []channelclient.ToolSpec{{Name: "rpa.click", Description: "Click a screen element", InputSchema: jsontext.Value(`{"type":"object"}`)}}
}

func (s *rpaSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Path == "/resources" {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"code":"common.not_found"}`)
		return
	}
	name, _ := channeltest.Call(r)
	s.mu.Lock()
	s.calls = append(s.calls, name)
	s.mu.Unlock()
	w.WriteHeader(http.StatusNotFound)
	fmt.Fprint(w, `{"code":"channel.tool_not_found"}`)
}

func (s *rpaSource) called() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

// event reports a custom Channel event through the real ingress and returns its committed log sequence.
func (d messageDelivery) event(t *testing.T, name string, at time.Time, data string) int64 {
	t.Helper()
	err := d.channels.WithSession(t.Context(), d.id, "fixture", func(bound context.Context, channel model.Channel) error {
		result, err := d.channels.ReportEvent(bound, base.ChannelEvent{ChannelType: channel.ChannelType, AccountID: channel.AccountID, Type: name, Time: &at, Data: jsontext.Value(data)})
		if err == nil && result != event.Accepted {
			return fmt.Errorf("event was not accepted: %s", result)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := d.store.ListEventAdmissions(t.Context(), d.id, model.Page{Before: database.KeyPageEnd, Limit: 1})
	if err != nil || len(rows) != 1 || rows[0].Type != name {
		t.Fatalf("missing committed event: %+v, %v", rows, err)
	}
	return rows[0].Sequence
}

func eventAutomation(t *testing.T, store *db.Store, name string, rules []model.SessionRules) model.Automation {
	t.Helper()
	encoded, err := sqltype.EncodeJSON(rules)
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
	row := model.Automation{Action: action, ID: base.NewTaskID(), Subject: auth.LocalAdmin, Name: "events", Enabled: true, Trigger: "event", Events: sqltype.StringList{name}, SessionRules: encoded, MessageFilters: filters}
	if err := store.CreateAutomation(t.Context(), &row); err != nil {
		t.Fatal(err)
	}
	return row
}

// countingFunctions accepts fixture.run with a chosen queue declaration and counts invocations with their event input.
type countingFunctions struct {
	fixtureFunctions
	coalesce string
	// gate, when set, holds the first invocation until it closes or the Run is canceled.
	gate    chan struct{}
	entered chan struct{}
	once    sync.Once
	mu      sync.Mutex
	events  []model.EventInput
}

func (f *countingFunctions) AcceptAction(ctx context.Context, name string, input jsontext.Value, bindings ...model.PluginActionBindings) (model.PluginSnapshot, error) {
	snapshot, err := f.fixtureFunctions.AcceptAction(ctx, name, input, bindings...)
	snapshot.Tool.Coalesce = f.coalesce
	return snapshot, err
}

func (f *countingFunctions) BindAction(ctx context.Context, name string, input jsontext.Value, _ ...*model.BoundAutomationAction) (model.PluginSnapshot, error) {
	return f.AcceptAction(ctx, name, input)
}

func (f *countingFunctions) RunAccepted(ctx context.Context, _ *model.PluginSnapshot, input *model.InvocationInput) (script.Result, error) {
	first := false
	f.once.Do(func() { first = f.gate != nil })
	if first {
		close(f.entered)
		select {
		case <-f.gate:
		case <-ctx.Done():
			return script.Result{}, ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if input.Event != nil {
		f.events = append(f.events, *input.Event)
	}
	return script.Result{Output: jsontext.Value(`{}`)}, nil
}

func (f *countingFunctions) invoked() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.events)
}

// executionStatuses counts one Automation's durable outcomes by status through the test's separate read connection.
func executionStatuses(t *testing.T, read *sql.Conn, id base.TaskID) map[string]int {
	t.Helper()
	rows, err := read.QueryContext(t.Context(), `SELECT status, reason, COUNT(*) FROM event_executions WHERE automation_id = $1 GROUP BY status, reason`, string(id))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var status, reason string
		var count int
		if err := rows.Scan(&status, &reason, &count); err != nil {
			t.Fatal(err)
		}
		if reason != "" {
			status += "/" + reason
		}
		out[status] += count
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestChannelEventBurstAdmitsEveryEvent covers I13: a burst far beyond the 256-entry volatile queues commits every
// event first, and the log consumer records exactly one durable outcome per event and Automation; nothing is silently lost.
func TestChannelEventBurstAdmitsEveryEvent(t *testing.T) {
	t.Parallel()
	const burst = 600
	for _, coalesce := range []string{"none", "latest"} {
		t.Run(coalesce, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
				delivery := newDelivery(t, store, &rpaSource{})
				functions := &countingFunctions{coalesce: coalesce}
				s := windowFixture(t, h, store, delivery.channels, functions, &recordingPublisher{})
				row := eventAutomation(t, store, "rpa.failed", []model.SessionRules{})
				delivery.listen(t, s)
				start := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
				var wg sync.WaitGroup
				var failed atomic.Int64
				for worker := range 6 {
					wg.Go(func() {
						for i := worker; i < burst; i += 6 {
							err := delivery.channels.WithSession(t.Context(), delivery.id, "fixture", func(bound context.Context, channel model.Channel) error {
								at := start.Add(time.Duration(i) * time.Millisecond)
								result, err := delivery.channels.ReportEvent(bound, base.ChannelEvent{ChannelType: channel.ChannelType, AccountID: channel.AccountID, Type: "rpa.failed", Time: &at, Data: jsontext.Value(fmt.Sprintf(`{"n":%d}`, i))})
								if err == nil && result != event.Accepted {
									err = fmt.Errorf("event %d: %s", i, result)
								}
								return err
							})
							if err != nil {
								failed.Add(1)
								t.Error(err)
							}
						}
					})
				}
				wg.Wait()
				if failed.Load() > 0 {
					t.FailNow()
				}
				if total, err := store.CountEventAdmissions(t.Context(), delivery.id); err != nil || total != burst {
					t.Fatalf("committed events = %d, want %d: %v", total, burst, err)
				}
				deadline := time.Now().Add(60 * time.Second)
				read := dbtest.ReadConnection(t, h)
				var statuses map[string]int
				for {
					statuses = executionStatuses(t, read, row.ID)
					settled := 0
					for status, count := range statuses {
						if status == "succeeded" || status == "coalesced" || status == "rejected/queue_full" {
							settled += count
						}
					}
					if settled == burst {
						break
					}
					if time.Now().After(deadline) {
						t.Fatalf("outcomes did not settle: %v (invoked %d)", statuses, functions.invoked())
					}
					time.Sleep(20 * time.Millisecond)
				}
				if statuses["succeeded"] != functions.invoked() || statuses["succeeded"] == 0 {
					t.Fatalf("succeeded outcomes %d, invocations %d: %v", statuses["succeeded"], functions.invoked(), statuses)
				}
				if coalesce == "none" && statuses["coalesced"] != 0 || coalesce == "latest" && statuses["rejected/queue_full"] != 0 {
					t.Fatalf("%s outcomes = %v", coalesce, statuses)
				}
				if gaps, err := store.ListEventGaps(t.Context(), model.Page{}); err != nil || len(gaps) != 0 {
					t.Fatalf("unexpected gaps: %+v %v", gaps, err)
				}
			})
		})
	}
}

// TestSessionlessChannelEventRunsInstalledFunction covers F9: a tool-only Channel without session.list triggers an
// installed function through a Channel-wide rule. Admission never enumerates sessions, and the function reads the
// complete event from morning.context.invocation.event.
func TestSessionlessChannelEventRunsInstalledFunction(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		source := &rpaSource{}
		delivery := newDelivery(t, store, source)
		s, p, ctx := installedFixture(t, h, store, delivery.channels, pauseEntry(func(context.Context) (string, error) { return `{}`, nil }))
		code := `export default () => {const i=morning.context.invocation;const e=i.event;return {channelID:e.channelID,type:e.type,time:e.time,step:e.data.step,status:e.data.status,source:i.source,sources:i.sources}}`
		bundle := model.PluginBundle{Manifest: model.PluginManifest{Name: "rpa-watch", Version: "1.0.0", Permissions: []string{model.PluginPermEventsRead, model.PluginPermChannelsRead}, Description: "Watch RPA", Tools: map[string]model.PluginTool{"observe": {Description: "Observe", Script: "observe.js", InputSchema: jsontext.Value(`{"type":"object"}`), OutputSchema: jsontext.Value(`{"type":"object"}`)}}}, Files: map[string][]byte{"observe.js": []byte(code)}}
		if _, err := p.Install(ctx, bundle, ""); err != nil {
			t.Fatal(err)
		}
		row, err := s.Create(ctx, auth.LocalAdmin, model.AutomationChanges{Name: new("Watch"), Trigger: new("event"), Events: &[]string{"rpa.screen_changed"}, SessionRules: &[]model.SessionRules{{ChannelID: delivery.id, SessionIDs: []string{}}}, Action: &model.AutomationAction{Kind: "tool", Tool: "rpa-watch.observe", Input: jsontext.Value(`{}`)}})
		if err != nil {
			t.Fatal(err)
		}
		delivery.listen(t, s)
		at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
		sequence := delivery.event(t, "rpa.screen_changed", at, `{"step":3,"status":"ok"}`)
		outcome := delivery.waitOutcome(t, sequence, "succeeded", "failed", "rejected", "not_matched")
		if outcome.Status != "succeeded" || outcome.SessionID != "" || outcome.AutomationID != row.ID {
			t.Fatalf("event outcome = %+v", outcome)
		}
		for _, name := range source.called() {
			if name == channelclient.ToolSessionList || name == channelclient.ToolMessageList {
				t.Fatalf("event admission called %s on a Channel without it: %v", name, source.called())
			}
		}
		attempts, err := outcome.Attempts.Decode[[]model.EventAttempt]()
		if err != nil || len(attempts) != 1 || attempts[0].RunID == "" {
			t.Fatalf("attempts = %+v %v", attempts, err)
		}
		run, err := s.records.Run(t.Context(), attempts[0].RunID)
		if err != nil || run.Status != "succeeded" || run.OriginKind != model.RunOriginEvent {
			t.Fatalf("event Run = %+v %v", run, err)
		}
		cfg, err := run.Config.Decode[model.RunConfig]()
		if err != nil {
			t.Fatal(err)
		}
		channelRef := model.SessionRef{ChannelID: delivery.id}
		if cfg.Origin.Kind != model.RunOriginEvent || cfg.Origin.ChannelID != delivery.id || cfg.Origin.SessionID != "" || cfg.TriggerMessage != nil {
			t.Fatalf("event origin = %+v", cfg.Origin)
		}
		in := cfg.Invocation
		if in == nil || in.Event == nil || in.Event.ChannelID != delivery.id || in.Event.Type != "rpa.screen_changed" || !in.Event.Time.Equal(at) || in.Source == nil || *in.Source != channelRef || !slices.Equal(model.InvocationSourceRefs(in.Sources), []model.SessionRef{channelRef}) {
			t.Fatalf("frozen invocation = %+v", in)
		}
		var frozen map[string]any
		if err := json.Unmarshal(in.Event.Data, &frozen); err != nil || frozen["step"] != float64(3) || frozen["status"] != "ok" {
			t.Fatalf("frozen event data = %s %v", in.Event.Data, err)
		}
		result, err := s.records.Content(t.Context(), run.ResultContentID)
		if err != nil {
			t.Fatal(err)
		}
		var seen struct {
			ChannelID string             `json:"channelID"`
			Type      string             `json:"type"`
			Time      time.Time          `json:"time"`
			Step      int                `json:"step"`
			Status    string             `json:"status"`
			Source    model.SessionRef   `json:"source"`
			Sources   []model.SessionRef `json:"sources"`
		}
		if err := json.Unmarshal([]byte(result.Data), &seen); err != nil {
			t.Fatal(result.Data, err)
		}
		if seen.ChannelID != string(delivery.id) || seen.Type != "rpa.screen_changed" || !seen.Time.Equal(at) || seen.Step != 3 || seen.Status != "ok" || seen.Source != channelRef || !slices.Equal(seen.Sources, []model.SessionRef{channelRef}) {
			t.Fatalf("plugin saw %s", result.Data)
		}
	})
}

// deniedAccounts is a current non-administrator principal whose Channel read grant was revoked after the Automation was saved.
type deniedAccounts struct{}

func (deniedAccounts) Get(context.Context, string) (*auth.Principal, error) {
	return &auth.Principal{Kind: auth.APIKey, APIKeyID: string(base.NewAPIKeyID()), ChannelPermissions: []base.ChannelPermission{}}, nil
}

// TestChannelEventAdmissionRequiresSourceGrant checks the single source-grant decision: without a current read grant
// on the event's Channel, admission records a durable rejection and never invokes the function or reads the source.
func TestChannelEventAdmissionRequiresSourceGrant(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		source := &rpaSource{}
		delivery := newDelivery(t, store, source)
		functions := &countingFunctions{coalesce: "latest"}
		s := windowFixture(t, h, store, delivery.channels, functions, &recordingPublisher{})
		s.accounts = deniedAccounts{}
		row := eventAutomation(t, store, "rpa.screen_changed", []model.SessionRules{{ChannelID: delivery.id, SessionIDs: []string{}}})
		delivery.listen(t, s)
		sequence := delivery.event(t, "rpa.screen_changed", time.Now(), `{"step":3,"status":"ok"}`)
		outcome := delivery.waitOutcome(t, sequence, "rejected", "succeeded", "queued", "not_matched")
		if outcome.Status != "rejected" || outcome.Reason != "source_permission" || outcome.AutomationID != row.ID {
			t.Fatalf("revoked grant outcome = %+v", outcome)
		}
		if functions.invoked() != 0 || len(source.called()) != 0 {
			t.Fatalf("revoked grant reached the function or source: %d %v", functions.invoked(), source.called())
		}
		if runs, err := s.records.Runs(t.Context(), execution.RunFilter{AutomationID: string(row.ID)}, "", "", 10); err != nil || len(runs) != 0 {
			t.Fatalf("revoked grant started Runs: %+v %v", runs, err)
		}
	})
}

// TestQueuedChannelEventResumesAfterRestart checks that not-started event work keeps its frozen event across restart:
// the next process runs it once with the original data, and the interrupted attempt is never invoked again.
func TestQueuedChannelEventResumesAfterRestart(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		delivery := newDelivery(t, store, &rpaSource{})
		gate := make(chan struct{})
		t.Cleanup(sync.OnceFunc(func() { close(gate) }))
		before := &countingFunctions{coalesce: "none", gate: gate, entered: make(chan struct{})}
		first := windowFixture(t, h, store, delivery.channels, before, &recordingPublisher{})
		eventAutomation(t, store, "rpa.failed", []model.SessionRules{{ChannelID: delivery.id, SessionIDs: []string{}}})
		delivery.listen(t, first)
		started := delivery.event(t, "rpa.failed", time.Now(), `{"n":1}`)
		select {
		case <-before.entered:
		case <-time.After(5 * time.Second):
			t.Fatal("first event did not start")
		}
		queued := delivery.event(t, "rpa.failed", time.Now(), `{"n":2}`)
		delivery.waitOutcome(t, queued, "queued")
		first.Close()
		first.engine.Close()
		after := &countingFunctions{coalesce: "none"}
		second := windowFixture(t, h, store, delivery.channels, after, &recordingPublisher{})
		delivery.listen(t, second)
		delivery.waitOutcome(t, queued, "succeeded")
		if outcome := delivery.waitOutcome(t, started, "interrupted", "canceled"); outcome.Status == "succeeded" {
			t.Fatalf("started attempt reran: %+v", outcome)
		}
		after.mu.Lock()
		defer after.mu.Unlock()
		if len(after.events) != 1 || after.events[0].Type != "rpa.failed" || string(after.events[0].Data) != `{"n":2}` {
			t.Fatalf("resumed invocations = %+v", after.events)
		}
	})
}
