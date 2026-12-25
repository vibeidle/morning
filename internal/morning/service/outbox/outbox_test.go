package outbox

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type queueSource struct {
	offline atomic.Bool
	client  *channelclient.Client
	preSend func(channelclient.SendReq) error
}

func (q *queueSource) IsOnline(base.ChannelID) bool { return !q.offline.Load() }

func (q *queueSource) CallTool(ctx context.Context, request model.ToolInvocation, _ func(model.ToolFrame) error) (jsontext.Value, error) {
	if q.offline.Load() {
		return nil, errors.ErrUnavailable
	}
	if q.preSend != nil {
		var req channelclient.SendReq
		if err := json.Unmarshal(request.Arguments, &req); err == nil {
			if err := q.preSend(req); err != nil {
				return nil, err
			}
		}
	}
	return q.client.CallTool(ctx, channelclient.ToolRequest{CallID: string(request.CallID), Name: request.Name, Arguments: request.Arguments}, nil)
}

// sentResult builds one Message per content block for the fake Channel.
func sentResult(request channelclient.SendReq, id string) channelclient.SendResp {
	messages := make([]channelclient.MessageResp, 0, len(request.Contents))
	for _, content := range request.Contents {
		messages = append(messages, channelclient.MessageResp{ID: id, SessionID: request.SessionID, Type: content.Type, Content: content.Content})
	}
	return channelclient.SendResp{Messages: messages}
}

func newQueueSource(t *testing.T, call func(context.Context, channelclient.SendReq) (channelclient.SendResp, error)) *queueSource {
	t.Helper()
	return &queueSource{client: channelclient.New(transportFunc(func(r *http.Request) (*http.Response, error) {
		var request struct {
			Arguments jsontext.Value `json:"arguments"`
		}
		if err := json.UnmarshalRead(r.Body, &request); err != nil {
			return nil, err
		}
		var req channelclient.SendReq
		if err := json.Unmarshal(request.Arguments, &req); err != nil {
			return nil, err
		}
		value, err := call(r.Context(), req)
		status := http.StatusOK
		code := "ok"
		message := ""
		if err != nil {
			if errors.Is(err, errors.ErrPermissionDenied) {
				status = http.StatusForbidden
				code = "common.permission_denied"
			} else if errors.Is(err, errors.ErrBadRequest) {
				status = http.StatusBadRequest
				code = "common.bad_request"
			} else if errors.Is(err, errors.ErrInvalidArgument) {
				status = http.StatusBadRequest
				code = "common.invalid_argument"
			} else {
				status = http.StatusInternalServerError
				code = "common.internal"
			}
			message = "source failed"
		}
		raw, err := json.Marshal(struct {
			Code    string                 `json:"code"`
			Data    channelclient.SendResp `json:"data"`
			Message string                 `json:"message,omitempty"`
		}{code, value, message})
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
	}), time.Second)}
}

// recordingPublisher records published events for event contract assertions.
type recordingPublisher struct {
	mu     sync.Mutex
	values []event.Event
}

func (p *recordingPublisher) Publish(_ context.Context, value event.Event) (event.PublishResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.values = append(p.values, value)
	return event.Accepted, nil
}

// payloads returns raw payloads for the given event type.
func (p *recordingPublisher) payloads(name string) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var result []string
	for _, value := range p.values {
		if value.Type == name {
			result = append(result, string(value.Data))
		}
	}
	return result
}

func newTestService(t *testing.T, store *db.Store, source ChannelCaller) *Service {
	t.Helper()
	return newTestServiceWith(t, store, source, nil)
}

func newTestServiceWith(t *testing.T, store *db.Store, source ChannelCaller, publisher Publisher) *Service {
	t.Helper()
	return New(store, source, time.Second, publisher)
}

func seedChannel(t *testing.T, store *db.Store, name string) base.ChannelID {
	t.Helper()
	row, err := store.EnsureChannel(t.Context(), "mock", name)
	if err != nil {
		t.Fatal(err)
	}
	return row.ID
}

func textContents(values ...string) []model.OutboxContentItem {
	contents := make([]model.OutboxContentItem, len(values))
	for i, value := range values {
		contents[i] = model.OutboxContentItem{Type: base.MessageTypeText, Content: value}
	}
	return contents
}

func createTask(t *testing.T, svc *Service, name string, targets []model.OutboxTarget, contents []model.OutboxContentItem, priority int, at *time.Time) *model.Outbox {
	t.Helper()
	task, err := svc.CreateTask(t.Context(), model.OutboxDraft{
		Targets:     targets,
		Candidates:  []model.OutboxCandidateDraft{{Contents: contents}},
		Requested:   model.OutboxRequestedSend,
		AuthorKind:  model.OutboxAuthorPrincipal,
		AuthorID:    "usr-test",
		Priority:    priority,
		ScheduledAt: at,
		Name:        name,
	})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

// drain synchronously consumes the given Channel until no claimable targets remain.
func drain(t *testing.T, svc *Service, ch base.ChannelID) {
	t.Helper()
	q := NewQueue(svc.store, svc)
	q.ctx = t.Context()
	q.consumeAll(string(ch))
}

func TestChannelQueueCancellation(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"stop", "context", "task"} {
		t.Run(mode, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
				ch := seedChannel(t, store, "cancel-wait")
				started := make(chan struct{})
				var sentMu sync.Mutex
				var sent []string
				release := make(chan struct{})
				source := newQueueSource(t, func(ctx context.Context, r channelclient.SendReq) (channelclient.SendResp, error) {
					sentMu.Lock()
					sent = append(sent, r.Contents[0].Content)
					sentMu.Unlock()
					if r.Contents[0].Content == "first" {
						close(started)
						select {
						case <-release:
						case <-ctx.Done():
							return channelclient.SendResp{}, ctx.Err()
						}
					}
					return sentResult(r, "sent"), nil
				})
				svc := New(store, source, time.Hour, nil)
				createTask(t, svc, "first", []model.OutboxTarget{{ChannelID: string(ch), SessionID: "room"}}, textContents("first"), 100, nil)
				next := createTask(t, svc, "next", []model.OutboxTarget{{ChannelID: string(ch), SessionID: "room"}}, textContents("next"), 0, nil)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				svc.queue.Start(ctx)
				t.Cleanup(svc.queue.Stop)
				want := model.OutboxTargetStatusPending
				wantSent := []string{"first"}
				<-started
				switch mode {
				case "stop":
					svc.queue.Stop()
				case "context":
					cancel()
					svc.queue.wg.Wait()
				case "task":
					if _, _, err := svc.CancelTask(t.Context(), next.ID); err != nil {
						t.Fatal(err)
					}
					want = model.OutboxTargetStatusCanceled
					replacement := createTask(t, svc, "replacement", []model.OutboxTarget{{ChannelID: string(ch), SessionID: "room"}}, textContents("replacement"), 0, nil)
					close(release)
					waitTaskStatus(t, svc, replacement.ID, model.OutboxStatusDone)
					wantSent = append(wantSent, "replacement")
				}
				svc.queue.Stop()
				targets := targetsOf(t, svc, next.ID)
				sentMu.Lock()
				defer sentMu.Unlock()
				if !slices.Equal(sent, wantSent) || targets[0].Status != want || targets[0].CallID != "" {
					t.Fatalf("waiting target was claimed/sent: sent=%v target=%+v", sent, targets[0])
				}
			})
		})
	}
}

// waitTaskStatus waits for any terminal task status, then asserts the expected one.
func waitTaskStatus(t *testing.T, svc *Service, id, status string) model.Outbox {
	t.Helper()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		row, err := svc.GetTask(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if model.IsTerminalOutboxStatus(row.Status) {
			if row.Status != status {
				t.Fatalf("task %s reached %s, want %s: %+v", id, row.Status, status, row)
			}
			return *row
		}
		<-tick.C
	}
}

func targetsOf(t *testing.T, svc *Service, id string) []model.OutboxTarget {
	t.Helper()
	rows, total, err := svc.ListTargets(t.Context(), id, "", model.Page{Limit: 100})
	if err != nil || int(total) != len(rows) {
		t.Fatal(rows, total, err)
	}
	return rows
}

func TestTaskActionErrors(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		channelID := seedChannel(t, store, "actions")
		svc := newTestService(t, store, nil)
		task, err := svc.CreateTask(ctx, draftInput([]model.OutboxTarget{{ChannelID: string(channelID), SessionID: "s"}}, "hello"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.RetryTask(ctx, task.ID); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("retry a non-terminal draft: %v", err)
		}
		if _, err := svc.DiscardTask(ctx, task.ID); err != nil {
			t.Fatal(err)
		}
		for _, action := range []struct {
			name         string
			run          func(string) error
			afterDiscard error
		}{
			{"approve", func(id string) error {
				_, err := svc.ApproveTask(ctx, id, model.OutboxApproveInput{CandidateIndex: 0, Approver: "user"})
				return err
			}, errors.ErrConflict},
			{"discard", func(id string) error { _, err := svc.DiscardTask(ctx, id); return err }, errors.ErrConflict},
			{"cancel", func(id string) error { _, _, err := svc.CancelTask(ctx, id); return err }, nil},
			{"retry", func(id string) error { _, err := svc.RetryTask(ctx, id); return err }, errors.ErrInvalidArgument},
		} {
			for _, test := range []struct {
				id   string
				want error
			}{{"bad", errors.ErrInvalidArgument}, {string(base.NewOutboxID()), errors.ErrNotFound}, {task.ID, action.afterDiscard}} {
				if err := action.run(test.id); !errors.Is(err, test.want) {
					t.Errorf("%s(%s): got %v, want %v", action.name, test.id, err, test.want)
				}
			}
		}
		if err := svc.UpdateScheduledTask(ctx, string(base.NewOutboxID()), nil, new("new")); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("update missing scheduled task: %v", err)
		}
	})
}

// TestTaskExecutionAndAggregation verifies one call per target, terminal writes, count aggregation, and list filtering.
func TestTaskExecutionAndAggregation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ch := seedChannel(t, store, "aggregate")
		var calls atomic.Int64
		source := newQueueSource(t, func(_ context.Context, r channelclient.SendReq) (channelclient.SendResp, error) {
			calls.Add(1)
			if r.SessionID == "bad" {
				return sentResult(r, "possibly-sent"), errors.ErrUpstream
			}
			return sentResult(r, "sent-"+r.SessionID), nil
		})
		svc := newTestService(t, store, source)
		task := createTask(t, svc, "broadcast", []model.OutboxTarget{
			{ChannelID: string(ch), SessionID: "ok-1", SubsessionID: "thread"},
			{ChannelID: string(ch), SessionID: "bad"},
			{ChannelID: string(ch), SessionID: "ok-2"},
		}, textContents("one", "two"), 7, nil)
		if task.Status != model.OutboxStatusPending || task.TotalCount != 3 || task.SelectedCandidate == nil || *task.SelectedCandidate != 0 {
			t.Fatalf("unexpected prepared task: %+v", task)
		}

		drain(t, svc, ch)
		final, err := svc.GetTask(t.Context(), task.ID)
		if err != nil || final.Status != model.OutboxStatusPartial || final.DoneCount != 2 || final.FailedCount != 1 || final.CanceledCount != 0 {
			t.Fatalf("aggregate=%+v calls=%d err=%v", final, calls.Load(), err)
		}

		targets := targetsOf(t, svc, task.ID)
		if len(targets) != 3 || targets[0].Status != model.OutboxTargetStatusDone || targets[1].Status != model.OutboxTargetStatusFailed || targets[2].Status != model.OutboxTargetStatusDone {
			t.Fatalf("target statuses: %+v", targets)
		}
		if !slices.Equal(targets[0].MessageIDs, []string{"sent-ok-1", "sent-ok-1"}) || targets[0].CallID == "" || targets[0].StartedAt == nil || targets[0].FinishedAt == nil || targets[0].SubsessionID != "thread" {
			t.Fatalf("successful target lost result: %+v", targets[0])
		}
		if !slices.Equal(targets[1].MessageIDs, []string{"possibly-sent", "possibly-sent"}) || targets[1].ErrorCode == "" || targets[1].Error == "" {
			t.Fatalf("failed target lost partial result: %+v", targets[1])
		}

		filtered, total, err := svc.ListTasks(t.Context(), model.OutboxFilter{Statuses: []string{model.OutboxStatusPending, model.OutboxStatusPartial}, ChannelID: string(ch), SessionID: "bad", Page: model.Page{Limit: 10}})
		if err != nil || total != 1 || len(filtered) != 1 || filtered[0].ID != task.ID {
			t.Fatal(filtered, total, err)
		}
		if _, _, err := svc.ListTasks(t.Context(), model.OutboxFilter{Statuses: []string{model.OutboxStatusPartial, "cancelled"}, Page: model.Page{Limit: 10}}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatal("cancelled spelling accepted", err)
		}
	})
}

// TestTaskCreationValidation verifies that task limits, scheduling, and built-in Channel rejection apply before writes.
func TestTaskCreationValidation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ch := seedChannel(t, store, "validate")
		svc := newTestService(t, store, nil)
		one := []model.OutboxCandidateDraft{{Contents: textContents("x")}}
		cases := []struct {
			name       string
			targets    []model.OutboxTarget
			candidates []model.OutboxCandidateDraft
			priority   int
			requested  string
			author     string
			reason     string
		}{
			{"no targets", nil, one, 0, model.OutboxRequestedSend, model.OutboxAuthorPrincipal, ""},
			{"no candidates", []model.OutboxTarget{{ChannelID: string(ch), SessionID: "s"}}, nil, 0, model.OutboxRequestedSend, model.OutboxAuthorPrincipal, ""},
			{"priority", []model.OutboxTarget{{ChannelID: string(ch), SessionID: "s"}}, one, 101, model.OutboxRequestedSend, model.OutboxAuthorPrincipal, ""},
			{"builtin target", []model.OutboxTarget{{SessionID: "s"}}, one, 0, model.OutboxRequestedSend, model.OutboxAuthorPrincipal, ""},
			{"bad session", []model.OutboxTarget{{ChannelID: string(ch), SessionID: ""}}, one, 0, model.OutboxRequestedSend, model.OutboxAuthorPrincipal, ""},
			{"bad requested", []model.OutboxTarget{{ChannelID: string(ch), SessionID: "s"}}, one, 0, "auto", model.OutboxAuthorPrincipal, ""},
			{"missing reason", []model.OutboxTarget{{ChannelID: string(ch), SessionID: "s"}}, one, 0, model.OutboxRequestedSend, model.OutboxAuthorRun, ""},
			{"bad author", []model.OutboxTarget{{ChannelID: string(ch), SessionID: "s"}}, one, 0, model.OutboxRequestedSend, "manual", "why"},
			{"too many candidates", []model.OutboxTarget{{ChannelID: string(ch), SessionID: "s"}}, make([]model.OutboxCandidateDraft, 11), 0, model.OutboxRequestedSend, model.OutboxAuthorPrincipal, ""},
			{"author choice out of range", []model.OutboxTarget{{ChannelID: string(ch), SessionID: "s"}}, one, 0, model.OutboxRequestedSend, model.OutboxAuthorPrincipal, ""},
		}
		for _, tc := range cases {
			for i := range tc.candidates {
				tc.candidates[i] = model.OutboxCandidateDraft{Contents: textContents("x")}
			}
			choice := int64(0)
			if tc.name == "author choice out of range" {
				choice = 3
			}
			draft := model.OutboxDraft{
				Targets:      tc.targets,
				Candidates:   tc.candidates,
				AuthorChoice: &choice,
				Requested:    tc.requested,
				Reason:       tc.reason,
				AuthorKind:   tc.author,
				AuthorID:     "usr-test",
				Priority:     tc.priority,
			}
			if _, err := svc.CreateTask(t.Context(), draft); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("%s = %v, want invalid argument", tc.name, err)
			}
		}
		rows, total, err := svc.ListTasks(t.Context(), model.OutboxFilter{Page: model.Page{Limit: 10}})
		if err != nil || total != 0 || len(rows) != 0 {
			t.Fatal("invalid request persisted", rows, total, err)
		}
		for _, tc := range []struct{ priority, candidates int }{{0, 1}, {100, 10}} {
			candidates := make([]model.OutboxCandidateDraft, tc.candidates)
			for i := range candidates {
				candidates[i] = model.OutboxCandidateDraft{Contents: textContents("accepted")}
			}
			scheduled := time.Now().Add(2 * time.Minute)
			draft := model.OutboxDraft{Targets: []model.OutboxTarget{{ChannelID: string(ch), SessionID: "s"}}, Candidates: candidates, AuthorChoice: new(int64(tc.candidates - 1)), Requested: model.OutboxRequestedSend, AuthorKind: model.OutboxAuthorPrincipal, AuthorID: "usr-test", Priority: tc.priority, ScheduledAt: &scheduled}
			created, err := svc.CreateTask(t.Context(), draft)
			if err != nil {
				t.Fatalf("legal boundary %+v: %v", tc, err)
			}
			detail, err := svc.GetTaskWithTargets(t.Context(), created.ID)
			if err != nil || detail.Task.Priority != tc.priority || detail.Task.Status != model.OutboxStatusScheduled || len(detail.Candidates) != tc.candidates || len(detail.Targets) != 1 || detail.Targets[0].SessionID != "s" {
				t.Fatalf("legal boundary persisted incorrectly: %+v, %v", detail, err)
			}
			contents, err := detail.Candidates[tc.candidates-1].Contents.Decode[[]model.OutboxContentItem]()
			if err != nil || len(contents) != 1 || contents[0].Content != "accepted" {
				t.Fatalf("legal boundary contents = %+v, %v", contents, err)
			}
		}
	})
}

func TestCreateTaskAndAddCandidateAlignWithValidateSendRequest(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ch := seedChannel(t, store, "validate-send-align")
		svc := newTestService(t, store, nil)

		blocks := func(n int) []model.OutboxContentItem {
			items := make([]model.OutboxContentItem, n)
			for i := range items {
				items[i] = model.OutboxContentItem{Type: base.MessageTypeText, Content: "x"}
			}
			return items
		}

		invalidCases := []struct {
			name    string
			targets []model.OutboxTarget
			blocks  []model.OutboxContentItem
		}{
			{
				name:    "101 content blocks",
				targets: []model.OutboxTarget{{ChannelID: string(ch), SessionID: "s1"}},
				blocks:  blocks(101),
			},
			{
				name: "mutually exclusive subsession and anchor",
				targets: []model.OutboxTarget{{
					ChannelID:       string(ch),
					SessionID:       "s1",
					SubsessionID:    "sub-1",
					AnchorMessageID: "msg-1",
				}},
				blocks: blocks(1),
			},
			{
				name: "invalid subsessionID format",
				targets: []model.OutboxTarget{{
					ChannelID:    string(ch),
					SessionID:    "s1",
					SubsessionID: "   ",
				}},
				blocks: blocks(1),
			},
			{
				name: "invalid anchorMessageID format",
				targets: []model.OutboxTarget{{
					ChannelID:       string(ch),
					SessionID:       "s1",
					AnchorMessageID: "bad\x00anchor",
				}},
				blocks: blocks(1),
			},
			{
				name: "second target violates thread exclusivity",
				targets: []model.OutboxTarget{
					{ChannelID: string(ch), SessionID: "s1"},
					{ChannelID: string(ch), SessionID: "s2", SubsessionID: "sub-2", AnchorMessageID: "msg-2"},
				},
				blocks: blocks(1),
			},
		}

		for _, tc := range invalidCases {
			draft := model.OutboxDraft{
				Targets:    tc.targets,
				Candidates: []model.OutboxCandidateDraft{{Contents: tc.blocks}},
				Requested:  model.OutboxRequestedDraft,
				AuthorKind: model.OutboxAuthorPrincipal,
				AuthorID:   "usr-test",
			}
			if _, err := svc.CreateTask(t.Context(), draft); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("CreateTask(%s) = %v, want ErrInvalidArgument", tc.name, err)
			}
		}

		rows, total, err := svc.ListTasks(t.Context(), model.OutboxFilter{Page: model.Page{Limit: 10}})
		if err != nil || total != 0 || len(rows) != 0 {
			t.Fatalf("invalid tasks persisted: rows=%d total=%d err=%v", len(rows), total, err)
		}

		validDraft := model.OutboxDraft{
			Targets: []model.OutboxTarget{
				{ChannelID: string(ch), SessionID: "s1", SubsessionID: "thread-1"},
			},
			Candidates: []model.OutboxCandidateDraft{{Contents: blocks(100)}},
			Requested:  model.OutboxRequestedDraft,
			AuthorKind: model.OutboxAuthorPrincipal,
			AuthorID:   "usr-test",
		}
		task, err := svc.CreateTask(t.Context(), validDraft)
		if err != nil {
			t.Fatalf("CreateTask(100 blocks) failed: %v", err)
		}

		detail, err := svc.GetTaskWithTargets(t.Context(), task.ID)
		if err != nil || len(detail.Candidates) != 1 || len(detail.Targets) != 1 {
			t.Fatalf("GetTaskWithTargets = %+v, %v", detail, err)
		}
		persisted, err := detail.Candidates[0].Contents.Decode[[]model.OutboxContentItem]()
		if err != nil || len(persisted) != 100 {
			t.Fatalf("decode persisted contents: len=%d err=%v", len(persisted), err)
		}
		sendContents := make([]channelclient.SendContent, len(persisted))
		for i, c := range persisted {
			sendContents[i] = channelclient.SendContent{Type: c.Type, Content: c.Content, Mentions: c.Mentions, ReplyToMessageID: c.ReplyToMessageID}
		}
		if err := channelclient.ValidateSendRequest(channelclient.SendReq{
			SessionID:       detail.Targets[0].SessionID,
			SubsessionID:    detail.Targets[0].SubsessionID,
			AnchorMessageID: detail.Targets[0].AnchorMessageID,
			Contents:        sendContents,
			Options:         detail.Task.Options.Bytes(),
		}); err != nil {
			t.Fatalf("consumer ValidateSendRequest rejected admitted task: %v", err)
		}

		if _, err := svc.AddCandidate(t.Context(), task.ID, blocks(101), "too many", model.OutboxAuthorPrincipal, "usr-test"); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("AddCandidate(101 blocks) = %v, want ErrInvalidArgument", err)
		}
		oversized := []model.OutboxContentItem{
			{Type: base.MessageTypeText, Content: strings.Repeat("a", 250000)},
			{Type: base.MessageTypeText, Content: strings.Repeat("b", 250000)},
			{Type: base.MessageTypeText, Content: strings.Repeat("c", 250000)},
			{Type: base.MessageTypeText, Content: strings.Repeat("d", 250000)},
			{Type: base.MessageTypeText, Content: strings.Repeat("e", 100000)},
		}
		if _, err := svc.AddCandidate(t.Context(), task.ID, oversized, "too large", model.OutboxAuthorPrincipal, "usr-test"); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("AddCandidate(>1MiB) = %v, want ErrInvalidArgument", err)
		}
		if _, err := svc.AddCandidate(t.Context(), task.ID, blocks(100), "exact limit", model.OutboxAuthorPrincipal, "usr-test"); err != nil {
			t.Fatalf("AddCandidate(100 blocks) failed: %v", err)
		}

		baseChunks := func(extra int) []model.OutboxContentItem {
			return []model.OutboxContentItem{
				{Type: base.MessageTypeText, Content: strings.Repeat("a", 250000)},
				{Type: base.MessageTypeText, Content: strings.Repeat("b", 250000)},
				{Type: base.MessageTypeText, Content: strings.Repeat("c", 250000)},
				{Type: base.MessageTypeText, Content: strings.Repeat("d", 250000)},
				{Type: base.MessageTypeText, Content: strings.Repeat("e", extra)},
			}
		}
		lo, hi := 0, 50000
		for lo < hi {
			mid := (lo + hi + 1) / 2
			_, err := svc.CreateTask(t.Context(), model.OutboxDraft{
				Targets:    []model.OutboxTarget{{ChannelID: string(ch), SessionID: "s"}},
				Candidates: []model.OutboxCandidateDraft{{Contents: baseChunks(mid)}},
				Requested:  model.OutboxRequestedDraft,
				AuthorKind: model.OutboxAuthorPrincipal,
				AuthorID:   "usr-test",
			})
			if err == nil {
				lo = mid
			} else {
				hi = mid - 1
			}
		}
		boundaryTask, err := svc.CreateTask(t.Context(), model.OutboxDraft{
			Targets:    []model.OutboxTarget{{ChannelID: string(ch), SessionID: "s"}},
			Candidates: []model.OutboxCandidateDraft{{Contents: baseChunks(lo)}},
			Requested:  model.OutboxRequestedDraft,
			AuthorKind: model.OutboxAuthorPrincipal,
			AuthorID:   "usr-test",
		})
		if err != nil {
			t.Fatalf("CreateTask at exact 1 MiB boundary (extra=%d) failed: %v", lo, err)
		}
		if _, err := svc.AddCandidate(t.Context(), boundaryTask.ID, baseChunks(lo), "exact boundary", model.OutboxAuthorPrincipal, "usr-test"); err != nil {
			t.Fatalf("AddCandidate rejected exact 1 MiB boundary accepted by CreateTask (extra=%d): %v", lo, err)
		}
		if _, err := svc.AddCandidate(t.Context(), boundaryTask.ID, baseChunks(lo+1), "over boundary", model.OutboxAuthorPrincipal, "usr-test"); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("AddCandidate(boundary+1) = %v, want ErrInvalidArgument", err)
		}
	})
}

// TestQueuePriorityAndSerialization verifies serial execution within a Channel by priority and task creation order.
func TestQueuePriorityAndSerialization(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ch := seedChannel(t, store, "priority")
		var mu sync.Mutex
		var calls []string
		var inFlight atomic.Int64
		source := newQueueSource(t, func(_ context.Context, r channelclient.SendReq) (channelclient.SendResp, error) {
			if inFlight.Add(1) != 1 {
				t.Error("overlapping sends in one channel")
			}
			defer inFlight.Add(-1)
			mu.Lock()
			calls = append(calls, r.SessionID)
			mu.Unlock()
			return sentResult(r, r.Contents[0].Content), nil
		})
		svc := newTestService(t, store, source)
		createTask(t, svc, "low", []model.OutboxTarget{{ChannelID: string(ch), SessionID: "low"}}, textContents("low"), 0, nil)
		createTask(t, svc, "high", []model.OutboxTarget{{ChannelID: string(ch), SessionID: "high-1"}, {ChannelID: string(ch), SessionID: "high-2"}}, textContents("high"), 10, nil)
		drain(t, svc, ch)
		mu.Lock()
		defer mu.Unlock()
		if !slices.Equal(calls, []string{"high-1", "high-2", "low"}) || inFlight.Load() != 0 {
			t.Fatal(calls, inFlight.Load())
		}
	})
}

// TestScheduledTaskMaterialization verifies that scheduled tasks are unclaimable and execute once after becoming due.
func TestScheduledTaskMaterialization(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ch := seedChannel(t, store, "scheduled")
		source := newQueueSource(t, func(_ context.Context, r channelclient.SendReq) (channelclient.SendResp, error) {
			return sentResult(r, "sent"), nil
		})
		svc := newTestService(t, store, source)
		at := time.Now().Add(time.Hour)
		task := createTask(t, svc, "later", []model.OutboxTarget{{ChannelID: string(ch), SessionID: "s"}}, textContents("later"), 0, &at)
		if task.Status != model.OutboxStatusScheduled || task.TotalCount != 1 {
			t.Fatalf("scheduled task=%+v", task)
		}
		if claimed, err := store.ClaimOutboxNext(t.Context(), string(ch)); err != nil || claimed != nil {
			t.Fatal("scheduled target was claimed", claimed, err)
		}
		if ids, err := store.DueOutboxTaskIDs(t.Context(), time.Now(), 10); err != nil || slices.Contains(ids, task.ID) {
			t.Fatal("future task listed as due", ids, err)
		}
		if err := handle.Write().Model(&model.Outbox{}).Where("id = ?", task.ID).Update("scheduled_at", time.Now().Add(-time.Second)).Error; err != nil {
			t.Fatal(err)
		}
		ids, err := store.DueOutboxTaskIDs(t.Context(), time.Now(), 10)
		if err != nil || !slices.Contains(ids, task.ID) {
			t.Fatal(ids, err)
		}
		svc.scheduler.ctx = t.Context()
		if n := svc.scheduler.tick(); n != 1 {
			t.Fatalf("materialized %d tasks", n)
		}
		if err := store.MaterializeOutboxTask(t.Context(), task.ID, time.Now()); err != nil {
			t.Fatal("repeated materialize is not idempotent", err)
		}
		if err := store.MaterializeOutboxTask(t.Context(), string(base.NewOutboxID()), time.Now()); !errors.Is(err, errors.ErrNotFound) {
			t.Fatal("missing task materialized", err)
		}
		row, err := svc.GetTask(t.Context(), task.ID)
		if err != nil || row.Status != model.OutboxStatusPending {
			t.Fatal(row, err)
		}
		drain(t, svc, ch)
		final := waitTaskStatus(t, svc, task.ID, model.OutboxStatusDone)
		if final.DoneCount != 1 {
			t.Fatal(final)
		}
	})
}

func TestScheduledWorkWakesQueue(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		channelID := seedChannel(t, store, "wake")
		sent := make(chan string, 2)
		source := newQueueSource(t, func(_ context.Context, req channelclient.SendReq) (channelclient.SendResp, error) {
			sent <- req.SessionID
			return sentResult(req, "sent"), nil
		})
		svc := newTestService(t, store, source)
		svc.Start(t.Context())
		t.Cleanup(func() {
			if err := svc.Close(); err != nil {
				t.Error(err)
			}
		})
		for _, session := range []string{"first", "second"} {
			task := createTask(t, svc, session, []model.OutboxTarget{{ChannelID: string(channelID), SessionID: session}}, textContents("hello"), 0, new(time.Now().Add(time.Hour)))
			if err := handle.Write().Model(&model.Outbox{}).Where("id = ?", task.ID).Update("scheduled_at", time.Now().Add(-time.Second)).Error; err != nil {
				t.Fatal(err)
			}
			svc.scheduler.Wakeup()
			select {
			case got := <-sent:
				if got != session {
					t.Fatalf("sent to %q, want %q", got, session)
				}
			case <-time.After(time.Second):
				t.Fatal("due work did not wake the send queue")
			}
			if task := waitTaskStatus(t, svc, task.ID, model.OutboxStatusDone); task.DoneCount != 1 {
				t.Fatal(task)
			}
		}
	})
}

// TestCancelScheduledAndRunning verifies cancellation counts, preservation of in-flight results, and terminal-state conflicts.
func TestCancelScheduledAndRunning(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ch := seedChannel(t, store, "cancel")
		started, release := make(chan struct{}), make(chan struct{})
		var calls atomic.Int64
		source := newQueueSource(t, func(ctx context.Context, r channelclient.SendReq) (channelclient.SendResp, error) {
			calls.Add(1)
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return channelclient.SendResp{}, ctx.Err()
			}
			return sentResult(r, "actually-sent"), nil
		})
		svc := newTestService(t, store, source)

		at := time.Now().Add(time.Hour)
		scheduled := createTask(t, svc, "scheduled", []model.OutboxTarget{{ChannelID: string(ch), SessionID: "a"}, {ChannelID: string(ch), SessionID: "b"}}, textContents("x"), 0, &at)
		count, canceledTask, err := svc.CancelTask(t.Context(), scheduled.ID)
		if err != nil || count != 2 || canceledTask == nil {
			t.Fatal(count, err)
		}
		canceled, err := svc.GetTask(t.Context(), scheduled.ID)
		if err != nil || canceled.Status != model.OutboxStatusCanceled || canceled.CanceledCount != 2 || !canceled.CancelRequested {
			t.Fatal(canceled, err)
		}
		if count, _, err := svc.CancelTask(t.Context(), scheduled.ID); err != nil || count != 0 {
			t.Fatal("repeated cancel not idempotent", count, err)
		}
		if _, err := svc.RetryTask(t.Context(), scheduled.ID); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatal("canceled task retried", err)
		}

		running := createTask(t, svc, "running", []model.OutboxTarget{{ChannelID: string(ch), SessionID: "a"}, {ChannelID: string(ch), SessionID: "b"}}, textContents("x"), 0, nil)
		done := make(chan struct{})
		go func() {
			defer close(done)
			drain(t, svc, ch)
		}()
		<-started
		count, _, err = svc.CancelTask(t.Context(), running.ID)
		if err != nil || count != 1 {
			t.Fatal(count, err)
		}
		close(release)
		<-done
		final, err := svc.GetTask(t.Context(), running.ID)
		if err != nil || final.Status != model.OutboxStatusCanceled || final.DoneCount != 1 || final.CanceledCount != 1 || calls.Load() != 1 {
			t.Fatal(final, calls.Load(), err)
		}
		targets := targetsOf(t, svc, running.ID)
		if len(targets) != 2 || targets[0].Status != model.OutboxTargetStatusDone || !slices.Equal(targets[0].MessageIDs, []string{"actually-sent"}) || targets[1].Status != model.OutboxTargetStatusCanceled {
			t.Fatalf("cancel changed real results: %+v", targets)
		}
		if _, _, err := svc.CancelTask(t.Context(), running.ID); err != nil {
			t.Fatal(err)
		}
	})
}

// TestCanceledTargetSkipsSend verifies that a task target canceled after claiming neither calls the source nor counts as failed.
func TestCanceledTargetSkipsSend(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ch := seedChannel(t, store, "cancel-before-send")
		var calls atomic.Int64
		source := newQueueSource(t, func(context.Context, channelclient.SendReq) (channelclient.SendResp, error) {
			calls.Add(1)
			return channelclient.SendResp{}, nil
		})
		svc := newTestService(t, store, source)
		task := createTask(t, svc, "cancel", []model.OutboxTarget{{ChannelID: string(ch), SessionID: "a"}, {ChannelID: string(ch), SessionID: "b"}}, textContents("x"), 0, nil)
		claimed, err := store.ClaimOutboxNext(t.Context(), string(ch))
		if err != nil || claimed == nil {
			t.Fatal(claimed, err)
		}
		if _, _, err := svc.CancelTask(t.Context(), task.ID); err != nil {
			t.Fatal(err)
		}
		q := NewQueue(store, svc)
		q.ctx = t.Context()
		q.processItem(claimed)
		targets := targetsOf(t, svc, task.ID)
		if calls.Load() != 0 || targets[0].Status != model.OutboxTargetStatusCanceled || targets[0].Error != "" || targets[1].Status != model.OutboxTargetStatusCanceled {
			t.Fatalf("cancelled target sent or failed: %+v calls=%d", targets, calls.Load())
		}
	})
}

// TestRetryCreatesSingleSuccessor verifies that task-level retries copy only failed targets and remain idempotent.
func TestRetryCreatesSingleSuccessor(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ch := seedChannel(t, store, "retry")
		var fail atomic.Bool
		fail.Store(true)
		source := newQueueSource(t, func(_ context.Context, r channelclient.SendReq) (channelclient.SendResp, error) {
			return sentResult(r, "sent"), nil
		})
		source.preSend = func(r channelclient.SendReq) error {
			if r.SessionID != "ok" && fail.Load() {
				return errors.ErrPermissionDenied.New("pre-send permission failure")
			}
			return nil
		}
		svc := newTestService(t, store, source)
		task := createTask(t, svc, "retry", []model.OutboxTarget{{ChannelID: string(ch), SessionID: "ok"}, {ChannelID: string(ch), SessionID: "bad"}, {ChannelID: string(ch), SessionID: "other"}}, textContents("one"), 42, nil)
		drain(t, svc, ch)
		task, err := svc.GetTask(t.Context(), task.ID)
		if err != nil || task.Status != model.OutboxStatusPartial || task.DoneCount != 1 || task.FailedCount != 2 {
			t.Fatal(task, err)
		}

		var wg sync.WaitGroup
		results := make(chan *model.Outbox, 8)
		for range 8 {
			wg.Go(func() {
				row, err := svc.RetryTask(t.Context(), task.ID)
				if err != nil {
					t.Error(err)
					return
				}
				results <- row
			})
		}
		wg.Wait()
		close(results)
		retry := &model.Outbox{}
		for row := range results {
			if retry.ID != "" && retry.ID != row.ID {
				t.Fatal("duplicate retries")
			}
			retry = row
		}
		if retry.Priority != 42 || retry.RetryFromID == nil || *retry.RetryFromID != task.ID || retry.RootID != task.ID || retry.TotalCount != 2 || retry.Status != model.OutboxStatusPending {
			t.Fatal(retry)
		}
		if !strings.HasSuffix(retry.Name, " (retry)") {
			t.Fatal("retry name", retry.Name)
		}

		for depth := 1; depth <= db.MaxRetryDepth; depth++ {
			drain(t, svc, ch)
			got, err := svc.GetTask(t.Context(), retry.ID)
			if err != nil || got.Status != model.OutboxStatusFailed || got.RootID != task.ID {
				t.Fatal(got, err)
			}
			next, err := svc.RetryTask(t.Context(), retry.ID)
			if depth == db.MaxRetryDepth {
				if !errors.Is(err, errors.ErrInvalidArgument) {
					t.Fatal(err)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				retry = next
			}
		}
		fail.Store(false)
		success := createTask(t, svc, "success", []model.OutboxTarget{{ChannelID: string(ch), SessionID: "ok"}}, textContents("one"), 0, nil)
		drain(t, svc, ch)
		waitTaskStatus(t, svc, success.ID, model.OutboxStatusDone)
		if _, err := svc.RetryTask(t.Context(), success.ID); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatal("done task retried", err)
		}
	})
}

// TestCompletionWriteRetry verifies that failed terminal writes retry only local persistence, never sending again.
func TestCompletionWriteRetry(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ch := seedChannel(t, store, "write-retry")
		var calls, failures atomic.Int64
		source := newQueueSource(t, func(_ context.Context, r channelclient.SendReq) (channelclient.SendResp, error) {
			calls.Add(1)
			return sentResult(r, "known"), nil
		})
		svc := newTestService(t, store, source)
		task := createTask(t, svc, "once", []model.OutboxTarget{{ChannelID: string(ch), SessionID: "s"}}, textContents("once"), 0, nil)
		if err := handle.Write().Callback().Update().Before("gorm:update").Register("fail_target_once", func(tx *gorm.DB) {
			if tx.Statement.Table == "outbox_targets" && failures.Add(1) == 1 {
				tx.AddError(fmt.Errorf("transient write failure"))
			}
		}); err != nil {
			t.Fatal(err)
		}
		drain(t, svc, ch)
		saved := waitTaskStatus(t, svc, task.ID, model.OutboxStatusDone)
		if calls.Load() != 1 || saved.DoneCount != 1 {
			t.Fatal(saved, calls.Load())
		}
		targets := targetsOf(t, svc, task.ID)
		if len(targets) != 1 || !slices.Equal(targets[0].MessageIDs, []string{"known"}) {
			t.Fatal("completion was replayed or lost", targets)
		}
	})
}

// TestTaskMediaReferencePassThrough verifies unchanged stable media:// references at the target Channel and rejection of invalid references before sending.
func TestTaskMediaReferencePassThrough(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ch := seedChannel(t, store, "media")
		ref := "media://" + string(base.NewFileID())
		var sent int
		source := newQueueSource(t, func(_ context.Context, r channelclient.SendReq) (channelclient.SendResp, error) {
			sent++
			if len(r.Contents) != 1 || len(r.Contents[0].Media) != 1 || r.Contents[0].Media[0].URL != ref || r.Contents[0].Media[0].Size != 12 {
				t.Errorf("media reference changed or lost: %+v", r)
			}
			return sentResult(r, "sent"), nil
		})
		svc := newTestService(t, store, source)
		task := createTask(t, svc, "media", []model.OutboxTarget{{ChannelID: string(ch), SessionID: "s"}}, []model.OutboxContentItem{{Type: base.MessageTypeFile, Media: []base.Media{{URL: ref, Type: "file", Size: 12}}}}, 0, nil)
		drain(t, svc, ch)
		final := waitTaskStatus(t, svc, task.ID, model.OutboxStatusDone)
		targets := targetsOf(t, svc, task.ID)
		if sent != 1 || final.DoneCount != 1 || targets[0].Status != model.OutboxTargetStatusDone {
			t.Fatal(final, sent, targets)
		}

		bad := createTask(t, svc, "bad-media", []model.OutboxTarget{{ChannelID: string(ch), SessionID: "s"}}, []model.OutboxContentItem{{Type: base.MessageTypeImage, Content: "media://not-a-file"}}, 0, nil)
		drain(t, svc, ch)
		waitTaskStatus(t, svc, bad.ID, model.OutboxStatusFailed)
		if sent != 1 {
			t.Fatal("invalid media reached the source", sent)
		}
	})
}

// TestMediaContentPassesThrough verifies that media:// literals in text are not rewritten.
func TestMediaContentPassesThrough(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ch := seedChannel(t, store, "literal-media")
		ref := "media://" + string(base.NewFileID())
		contents := []model.OutboxContentItem{
			{Type: "text", Content: ref},
			{Type: "text", Content: ref + " is a file reference"},
		}
		var calls int
		source := newQueueSource(t, func(_ context.Context, r channelclient.SendReq) (channelclient.SendResp, error) {
			if len(r.Contents) != len(contents) || r.Contents[0].Content != contents[0].Content || r.Contents[1].Content != contents[1].Content {
				t.Errorf("content changed: %+v", r)
			}
			calls++
			return sentResult(r, "sent"), nil
		})
		svc := newTestService(t, store, source)
		task := createTask(t, svc, "literal", []model.OutboxTarget{{ChannelID: string(ch), SessionID: "s"}}, contents, 0, nil)
		drain(t, svc, ch)
		final := waitTaskStatus(t, svc, task.ID, model.OutboxStatusDone)
		if final.DoneCount != 1 {
			t.Fatalf("final=%+v calls=%d", final, calls)
		}
	})
}

// TestSessionIDIsNeverResolvedByName ensures task targets use exact source session IDs.
func TestSessionIDIsNeverResolvedByName(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ch := seedChannel(t, store, "exact-session")
		if err := handle.Write().Create(&model.Contact{ChannelID: ch, ID: "different-contact", Name: "exact-session"}).Error; err != nil {
			t.Fatal(err)
		}
		var calls int
		source := newQueueSource(t, func(_ context.Context, r channelclient.SendReq) (channelclient.SendResp, error) {
			calls++
			if r.SessionID != "exact-session" {
				t.Errorf("session rewritten: %q", r.SessionID)
			}
			return sentResult(r, "sent"), nil
		})
		svc := newTestService(t, store, source)
		task := createTask(t, svc, "exact", []model.OutboxTarget{{ChannelID: string(ch), SessionID: "exact-session"}}, textContents("hello"), 0, nil)
		drain(t, svc, ch)
		final := waitTaskStatus(t, svc, task.ID, model.OutboxStatusDone)
		targets := targetsOf(t, svc, task.ID)
		if final.DoneCount != 1 || targets[0].SessionID != "exact-session" {
			t.Fatal(final, targets, calls)
		}
	})
}

// TestIsPreSendLocalRejection verifies that common.bad_request and other local pre-send rejections
// only classify as definitely unsent when no message IDs were returned.
func TestIsPreSendLocalRejection(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name           string
		err            error
		messageIDCount int
		want           bool
	}{
		{name: "bad_request zero messages", err: errors.ErrBadRequest, messageIDCount: 0, want: true},
		{name: "bad_request new zero messages", err: errors.ErrBadRequest.New("malformed payload"), messageIDCount: 0, want: true},
		{name: "bad_request wrapped zero messages", err: fmt.Errorf("channel rejected: %w", errors.ErrBadRequest), messageIDCount: 0, want: true},
		{name: "bad_request with message IDs", err: errors.ErrBadRequest, messageIDCount: 1, want: false},
		{name: "bad_request wrapped with message IDs", err: fmt.Errorf("channel rejected: %w", errors.ErrBadRequest), messageIDCount: 2, want: false},
		{name: "invalid_argument zero messages", err: errors.ErrInvalidArgument, messageIDCount: 0, want: true},
		{name: "permission_denied zero messages", err: errors.ErrPermissionDenied, messageIDCount: 0, want: true},
		{name: "not_found zero messages", err: errors.ErrNotFound, messageIDCount: 0, want: true},
		{name: "internal zero messages", err: errors.ErrInternal, messageIDCount: 0, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isPreSendLocalRejection(tc.err, tc.messageIDCount); got != tc.want {
				t.Fatalf("isPreSendLocalRejection(%v, %d) = %v, want %v", tc.err, tc.messageIDCount, got, tc.want)
			}
		})
	}
}

// TestBadRequestPreSendRejectionSetsOutcomeKnown verifies that an outbox send refused by a Channel
// with HTTP 400 common.bad_request (and zero message IDs) fails with OutcomeUnknown=false.
func TestBadRequestPreSendRejectionSetsOutcomeKnown(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch := seedChannel(t, store, "bad-request")
		source := newQueueSource(t, func(_ context.Context, _ channelclient.SendReq) (channelclient.SendResp, error) {
			return channelclient.SendResp{}, errors.ErrBadRequest.New("malformed send payload")
		})
		svc := newTestService(t, store, source)
		task := createTask(t, svc, "bad-request", []model.OutboxTarget{{ChannelID: string(ch), SessionID: "room"}}, textContents("hello"), 0, nil)
		drain(t, svc, ch)
		waitTaskStatus(t, svc, task.ID, model.OutboxStatusFailed)

		detail, err := svc.GetTaskWithTargets(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(detail.Targets) != 1 {
			t.Fatalf("targets count = %d, want 1", len(detail.Targets))
		}
		target := detail.Targets[0]
		if target.Status != model.OutboxTargetStatusFailed {
			t.Fatalf("target status = %q, want %q", target.Status, model.OutboxTargetStatusFailed)
		}
		if target.OutcomeUnknown {
			t.Fatalf("target outcome_unknown = true, want false for common.bad_request pre-send rejection: %+v", target)
		}
		if target.ErrorCode != "common.bad_request" {
			t.Fatalf("target error_code = %q, want %q", target.ErrorCode, "common.bad_request")
		}
		if len(target.MessageIDs) != 0 {
			t.Fatalf("target message_ids = %v, want empty", target.MessageIDs)
		}
	})
}

// TestOutboxUpdatedEmittedOnIntermediateMutations verifies Deliverable 3:
// AddCandidate, UpdateCandidate, ApproveTask, UpdateScheduledTask, and RetryTask emit metadata-only outbox.updated events.
func TestOutboxUpdatedEmittedOnIntermediateMutations(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch := seedChannel(t, store, "outbox-updated")
		source := newQueueSource(t, func(_ context.Context, _ channelclient.SendReq) (channelclient.SendResp, error) {
			return channelclient.SendResp{}, errors.ErrBadRequest.New("boom")
		})
		pub := &recordingPublisher{}
		svc := newTestServiceWith(t, store, source, pub)

		draftTask, err := svc.CreateTask(ctx, model.OutboxDraft{
			Name:         "Scheduled Draft",
			Requested:    model.OutboxRequestedDraft,
			AuthorKind:   model.OutboxAuthorRun,
			AuthorID:     "run_1",
			Reason:       "draft for review",
			AutomationID: "task_auto_1",
			BotID:        "bot_1",
			ScheduledAt:  new(time.Now().Add(time.Hour)),
			Targets:      []model.OutboxTarget{{ChannelID: string(ch), SessionID: "room-1"}},
			Candidates:   []model.OutboxCandidateDraft{{Contents: textContents("SECRET_MESSAGE_BODY")}},
		})
		if err != nil {
			t.Fatal(err)
		}

		added, err := svc.AddCandidate(ctx, draftTask.ID, textContents("SECRET_ADDED_BODY"), "user edit", model.OutboxAuthorPrincipal, "admin")
		if err != nil {
			t.Fatal(err)
		}
		updatedCand, err := svc.UpdateCandidate(ctx, draftTask.ID, added.Position, "admin", textContents("SECRET_UPDATED_BODY"), "refined", added.ContentDigest, &added.EditVersion)
		if err != nil {
			t.Fatal(err)
		}
		approveIn := model.OutboxApproveInput{
			Approver:         "admin",
			RequestID:        "req-approve-1",
			CandidateIndex:   added.Position,
			ExpectedRevision: draftTask.Revision,
			CandidateDigest:  updatedCand.ContentDigest,
		}
		approvedFirst, err := svc.ApproveTask(ctx, draftTask.ID, approveIn)
		if err != nil {
			t.Fatal(err)
		}
		newAt := time.Now().Add(2 * time.Hour)
		newName := "Rescheduled Draft"
		if err := svc.UpdateScheduledTask(ctx, draftTask.ID, &newAt, &newName); err != nil {
			t.Fatal(err)
		}
		if _, _, err := svc.CancelTask(ctx, draftTask.ID); err != nil {
			t.Fatal(err)
		}
		replayedApprove, err := svc.ApproveTask(ctx, draftTask.ID, approveIn)
		if err != nil {
			t.Fatalf("idempotent ApproveTask replay after cancel: %v", err)
		}
		if replayedApprove.ID != approvedFirst.ID || replayedApprove.Status != model.OutboxStatusScheduled {
			t.Fatalf("idempotent ApproveTask replay receipt = %+v, want original scheduled receipt %+v", replayedApprove, approvedFirst)
		}

		failedTask := createTask(t, svc, "retry-src", []model.OutboxTarget{{ChannelID: string(ch), SessionID: "room-1"}}, textContents("SECRET_RETRY_BODY"), 0, nil)
		drain(t, svc, ch)
		waitTaskStatus(t, svc, failedTask.ID, model.OutboxStatusFailed)
		firstRetry, err := svc.RetryTask(ctx, failedTask.ID)
		if err != nil {
			t.Fatal(err)
		}
		secondRetry, err := svc.RetryTask(ctx, failedTask.ID)
		if err != nil {
			t.Fatal(err)
		}
		if secondRetry.ID != firstRetry.ID {
			t.Fatalf("idempotent RetryTask returned %s, want %s", secondRetry.ID, firstRetry.ID)
		}

		pub.mu.Lock()
		all := slices.Clone(pub.values)
		pub.mu.Unlock()

		var updatedEvents []event.Event
		sawCanceledFinished := false
		for _, ev := range all {
			if ev.Type == event.OutboxFinished {
				var fin model.OutboxFinished
				if json.Unmarshal(ev.Data, &fin) == nil && fin.OutboxID == draftTask.ID && fin.Status == model.OutboxStatusCanceled {
					sawCanceledFinished = true
				}
			}
			if ev.Type == event.OutboxUpdated {
				var body model.OutboxUpdated
				if json.Unmarshal(ev.Data, &body) == nil && body.OutboxID == draftTask.ID && sawCanceledFinished {
					t.Fatalf("idempotent approve replay emitted stale outbox.updated after cancel: %+v", body)
				}
				updatedEvents = append(updatedEvents, ev)
			}
		}
		if !sawCanceledFinished {
			t.Fatal("expected outbox.finished(canceled) for canceled draft task")
		}
		if len(updatedEvents) != 5 {
			t.Fatalf("outbox.updated count = %d, want 5 (%+v)", len(updatedEvents), updatedEvents)
		}
		for i, ev := range updatedEvents {
			raw := string(ev.Data)
			if strings.Contains(raw, "SECRET_") {
				t.Fatalf("outbox.updated[%d] leaked message content: %s", i, raw)
			}
			var body model.OutboxUpdated
			if err := json.Unmarshal(ev.Data, &body); err != nil {
				t.Fatalf("outbox.updated[%d] decode: %v", i, err)
			}
			if body.OutboxID == "" || body.Status == "" {
				t.Fatalf("outbox.updated[%d] missing id/status: %+v", i, body)
			}
		}
		var approvedBody model.OutboxUpdated
		if err := json.Unmarshal(updatedEvents[2].Data, &approvedBody); err != nil {
			t.Fatal(err)
		}
		if approvedBody.OutboxID != draftTask.ID || approvedBody.Status != model.OutboxStatusScheduled || approvedBody.AutomationID != "task_auto_1" || approvedBody.BotID != "bot_1" {
			t.Fatalf("approved outbox.updated = %+v, want scheduled with automationID/botID", approvedBody)
		}
	})
}
