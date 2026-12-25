package http

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	outboxservice "github.com/vibeidle/morning/internal/morning/service/outbox"
	"github.com/vibeidle/morning/pkg/database"
)

// TestOutboxCreateLimits verifies that bulk sending retains the limits of 10000 targets and 100 content items.
func TestOutboxCreateLimits(t *testing.T) {
	t.Parallel()
	targets := make([]OutboxTargetReq, 10000)
	for i := range targets {
		targets[i] = OutboxTargetReq{ChannelID: "channel", SessionID: "session"}
	}
	req := CreateOutboxReq{Targets: targets, Requested: "send", Candidates: []OutboxCandidateReq{{Contents: []OutboxContentItemReq{{Type: "text", Content: "hello"}}}}}
	if err := binding.Validator.ValidateStruct(req); err != nil {
		t.Fatalf("10000 targets rejected: %v", err)
	}
	req.Targets = append(req.Targets, req.Targets[0])
	if err := binding.Validator.ValidateStruct(req); err == nil {
		t.Fatal("accepted more than 10000 targets")
	}
	req.Targets = req.Targets[:1]
	req.Candidates = make([]OutboxCandidateReq, 11)
	for i := range req.Candidates {
		req.Candidates[i] = OutboxCandidateReq{Contents: []OutboxContentItemReq{{Type: "text", Content: "hello"}}}
	}
	if err := binding.Validator.ValidateStruct(req); err == nil {
		t.Fatal("accepted more than 10 candidates")
	}
	req.Candidates = req.Candidates[:1]
	req.Candidates[0].Contents = make([]OutboxContentItemReq, 101)
	for i := range req.Candidates[0].Contents {
		req.Candidates[0].Contents[i] = OutboxContentItemReq{Type: "text", Content: "hello"}
	}
	if err := binding.Validator.ValidateStruct(req); err == nil {
		t.Fatal("accepted more than 100 contents")
	}
	req.Candidates[0].Contents = req.Candidates[0].Contents[:1]
	req.Requested = "auto"
	if err := binding.Validator.ValidateStruct(req); err == nil {
		t.Fatal("accepted an unknown requested value")
	}
	if err := binding.Validator.ValidateStruct(ApproveOutboxReq{}); err == nil {
		t.Fatal("accepted an approval without candidate")
	}
}

func TestOutboxSchedule(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		fixture := newSendQueueFixture(t, store)
		outbox := outboxservice.New(store, fixture.channels, time.Second, nil)
		service := &Service{outbox: outbox}
		service.initOutboxRouter(fixture.router.Group("/api/v1", func(c *gin.Context) {
			c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), &auth.Principal{Kind: auth.LocalAdmin, Subject: "schedule-test"}))
		}))
		trace := &sendTrace{}
		channel, _ := fixture.source(t, "schedule", trace)
		t.Cleanup(func() { _ = outbox.Close() })
		outbox.Start(ctx)
		const path = "/api/v1/outbox"
		request := func(method, suffix, body string, status int) OutboxTaskResp {
			t.Helper()
			raw := localRequest(t, fixture.server.URL, method, path+suffix, body, nil, status)
			var response SuccessResp[OutboxTaskResp]
			if err := json.Unmarshal(raw, &response); err != nil || response.Code != "ok" || response.Data.ID == "" {
				t.Fatalf("%s %s: %s (%v)", method, suffix, raw, err)
			}
			return response.Data
		}
		waitDelivery := func(task OutboxTaskResp) {
			t.Helper()
			taskEventually(t, func() bool {
				stored := request("GET", "/"+task.ID, "", 200)
				if stored.Status != model.OutboxStatusDone {
					return false
				}
				if len(stored.Targets) != 1 || !slices.Equal(stored.Targets[0].MessageIDs, []string{task.Name}) {
					t.Fatalf("%s delivery: %+v", task.Name, stored.Targets)
				}
				return true
			})
		}
		create := func(name, requested string, at time.Time) OutboxTaskResp {
			t.Helper()
			body := fmt.Sprintf(`{"name":%q,"targets":[{"channelID":%q,"sessionID":%q}],"candidates":[{"contents":[{"type":"text","content":"hello"}]}],"requested":%q,"scheduledAt":%q}`, name, channel, name, requested, at.Format(time.RFC3339Nano))
			return request("POST", "", body, 202)
		}
		approve := func(task OutboxTaskResp) OutboxTaskResp {
			t.Helper()
			detail := request("GET", "/"+task.ID, "", 200)
			if len(detail.Candidates) == 0 {
				t.Fatalf("draft %s missing candidates: %+v", task.ID, detail)
			}
			body := fmt.Sprintf(`{"expectedRevision":%d,"requestID":%q,"candidateIndex":0,"candidateDigest":%q}`, detail.Revision, "req-schedule-"+task.ID, detail.Candidates[0].CandidateDigest)
			return request("POST", "/"+task.ID+"/approve", body, 200)
		}
		scan := func(at time.Time, want ...string) {
			t.Helper()
			ids, err := store.DueOutboxTaskIDs(ctx, at, 10)
			slices.Sort(ids)
			slices.Sort(want)
			if err != nil || !slices.Equal(ids, want) {
				t.Fatalf("due at %s: got %v, want %v, error %v", at, ids, want, err)
			}
			for _, id := range ids {
				if err := store.MaterializeOutboxTask(ctx, id, at); err != nil {
					t.Fatal(err)
				}
			}
		}

		now := time.Now().UTC().Truncate(time.Microsecond)
		future := now.Add(30 * time.Second)
		overdue := now.Add(-5 * time.Second)
		created := create("created", "send", future)
		if created.Status != model.OutboxStatusScheduled || created.ScheduledAt == nil || !created.ScheduledAt.Equal(future) {
			t.Fatalf("future send: %+v", created)
		}
		draft := create("approved", "draft", future)
		if draft.Status != model.OutboxStatusDraft || draft.ScheduledAt == nil || !draft.ScheduledAt.Equal(future) {
			t.Fatalf("future draft: %+v", draft)
		}
		approved := approve(draft)
		if approved.Status != model.OutboxStatusScheduled {
			t.Fatalf("future approval: got %s, want scheduled", approved.Status)
		}
		rescheduled := create("rescheduled", "send", now.Add(time.Hour))
		changed := now.Add(20 * time.Second)
		suffix := "/" + rescheduled.ID
		updated := request("PUT", suffix, fmt.Sprintf(`{"scheduledAt":%q}`, changed.Format(time.RFC3339Nano)), 200)
		if updated.Status != model.OutboxStatusScheduled || updated.ScheduledAt == nil || !updated.ScheduledAt.Equal(changed) {
			t.Fatalf("future reschedule: %+v", updated)
		}
		invalid := fmt.Sprintf(`{"scheduledAt":%q,"name":"too late"}`, overdue.Format(time.RFC3339Nano))
		raw := localRequest(t, fixture.server.URL, "PUT", path+suffix, invalid, nil, 400)
		var failure FailureResp[OutboxTaskResp]
		if err := json.Unmarshal(raw, &failure); err != nil || failure.Code != "common.invalid_argument" || failure.Message == "" || failure.Data != nil {
			t.Fatalf("overdue reschedule: %s (%v)", raw, err)
		}
		if stored := request("GET", suffix, "", 200); !reflect.DeepEqual(stored, updated) {
			t.Fatalf("rejected update changed task: got %+v, want %+v", stored, updated)
		}
		scan(changed.Add(-time.Microsecond))
		past := create("past", "send", overdue)
		if past.Status != model.OutboxStatusPending {
			t.Fatalf("overdue send: %+v", past)
		}
		waitDelivery(past)
		if got := trace.snapshot(); !slices.Equal(got, []string{"past:start", "past:end"}) {
			t.Fatalf("deliveries before the first scheduled time: %v", got)
		}
		scan(changed, updated.ID)
		scan(future.Add(-time.Microsecond))
		scan(future, created.ID, approved.ID)
		approvedPast := approve(create("approved-past", "draft", overdue))
		if approvedPast.Status != model.OutboxStatusPending {
			t.Fatalf("overdue approval: %+v", approvedPast)
		}
		for _, task := range []OutboxTaskResp{created, approved, updated, approvedPast} {
			waitDelivery(task)
		}
	})
}

// materializingOutbox simulates a due-state transition after the handler reads schedule state but before the cancellation transaction starts.
type materializingOutbox struct {
	OutboxService
	store *db.Store
}

// CancelTask Complete the due-state transition before the actual cancellation transaction to reproduce stale handler state.
func (s materializingOutbox) CancelTask(ctx context.Context, id string) (int64, *model.Outbox, error) {
	at := time.Now().Add(-time.Minute)
	if err := s.store.UpdateOutboxSchedule(ctx, id, &at, nil); err != nil {
		return 0, nil, err
	}
	if err := s.store.MaterializeOutboxTask(ctx, id, time.Now()); err != nil {
		return 0, nil, err
	}
	return s.OutboxService.CancelTask(ctx, id)
}

// TestCancelTaskUsesCommittedCount verifies that cancellation returns the actual canceled target count even when the schedule transitions at that moment.
func TestCancelTaskUsesCommittedCount(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		channel, err := store.EnsureChannel(ctx, "mock", "cancel-scheduled")
		if err != nil {
			t.Fatal(err)
		}
		inner := outboxservice.New(store, nil, time.Second, nil)
		at := time.Now().Add(time.Hour)
		targets := []model.OutboxTarget{{ChannelID: string(channel.ID), SessionID: "s1"}, {ChannelID: string(channel.ID), SessionID: "s2"}}
		task, err := inner.CreateTask(ctx, model.OutboxDraft{
			Targets:     targets,
			Candidates:  []model.OutboxCandidateDraft{{Contents: []model.OutboxContentItem{{Type: "text", Content: "hello"}}}},
			Requested:   model.OutboxRequestedSend,
			AuthorKind:  model.OutboxAuthorPrincipal,
			AuthorID:    "usr-test",
			ScheduledAt: &at,
			Name:        "scheduled",
		})
		if err != nil {
			t.Fatal(err)
		}
		s := &Service{outbox: materializingOutbox{OutboxService: inner, store: store}}
		router := gin.New()
		router.POST("/outbox/:outboxID/cancel", s.handleCancelOutboxTask)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest("POST", "/outbox/"+task.ID+"/cancel", nil))
		var response struct {
			Data OutboxCancelResp `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || w.Code != 200 || response.Data.Canceled != 2 || response.Data.Task.Status != model.OutboxStatusCanceled {
			t.Fatalf("actual canceled count lost: status=%d body=%s error=%v", w.Code, w.Body, err)
		}
		rows, total, err := store.ListOutboxTargets(ctx, task.ID, "", model.Page{Limit: 10})
		if err != nil || total != 2 || len(rows) != 2 || rows[0].Status != model.OutboxTargetStatusCanceled || rows[1].Status != model.OutboxTargetStatusCanceled {
			t.Fatalf("canceled targets=%+v, error=%v", rows, err)
		}
	})
}

// filterOutbox records filters parsed by the list handler without accessing storage.
type filterOutbox struct {
	OutboxService
	filter model.OutboxFilter
}

// ListTasks returns an empty page and retains filters for assertions on status parameter parsing.
func (s *filterOutbox) ListTasks(_ context.Context, f model.OutboxFilter) ([]model.Outbox, int64, error) {
	s.filter = f
	return []model.Outbox{}, 0, nil
}

// HydrateTasks returns an empty hydration map without accessing storage.
func (s *filterOutbox) HydrateTasks(context.Context, []model.Outbox, map[string][]model.OutboxTarget) (model.OutboxHydration, error) {
	return model.OutboxHydration{}, nil
}

// TestOutboxListStatusFilter verifies that status accepts comma-separated values, ignores empty items, and returns 400 for unknown values.
func TestOutboxListStatusFilter(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		query  string
		want   []string
		status int
	}{
		{name: "omitted", status: 200},
		{name: "single", query: "?status=draft", want: []string{model.OutboxStatusDraft}, status: 200},
		{name: "multiple", query: "?status=pending,scheduled,running", want: []string{model.OutboxStatusPending, model.OutboxStatusScheduled, model.OutboxStatusRunning}, status: 200},
		{name: "blank items ignored", query: "?status=%20draft%20,%20pending,,", want: []string{model.OutboxStatusDraft, model.OutboxStatusPending}, status: 200},
		{name: "empty", query: "?status=", status: 200},
		{name: "unknown", query: "?status=draft,cancelled", status: 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outbox := &filterOutbox{}
			service := &Service{outbox: outbox}
			router := gin.New()
			router.GET("/outbox", service.handleListOutboxTasks)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest("GET", "/outbox"+tc.query, nil))
			if w.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", w.Code, tc.status, w.Body)
			}
			if tc.status != 200 {
				return
			}
			if !slices.Equal(outbox.filter.Statuses, tc.want) {
				t.Fatalf("statuses %v, want %v", outbox.filter.Statuses, tc.want)
			}
		})
	}
}
