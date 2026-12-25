package http

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	outboxservice "github.com/vibeidle/morning/internal/morning/service/outbox"
	sdk "github.com/vibeidle/morning/pkg/channel"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

// sendTrace records source-side boundaries, never service call counts. Gates hold real SDK handlers.
type sendTrace struct {
	mu      sync.Mutex
	events  []string
	started chan string
	ended   chan time.Time
	gates   map[string]chan struct{}
	delay   time.Duration
	fail    string
}

func (s *sendTrace) record(event string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, event)
	if s.ended != nil && strings.HasSuffix(event, ":end") {
		s.ended <- time.Now()
	}
}

func (s *sendTrace) snapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.events)
}

func (s *sendTrace) handle(ctx context.Context, call *sdk.Call) error {
	var request channelmodel.SendRequest
	if err := json.Unmarshal(call.Arguments, &request); err != nil {
		return err
	}
	name := request.SessionID
	s.record(name + ":start")
	if s.started != nil {
		s.started <- name
	}
	result := channelmodel.SendResult{Messages: []channelmodel.Message{{ID: name, SessionID: name, Type: "text", Content: "sent"}}}
	var stream *sdk.SSEWriter
	if call.Stream {
		var err error
		stream, err = call.SentStream(result)
		if err != nil {
			s.record(name + ":end")
			return err
		}
		defer stream.Close()
	}
	if gate := s.gates[name]; gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			s.record(name + ":end")
			return ctx.Err()
		}
	}
	if s.delay > 0 {
		select {
		case <-time.After(s.delay):
		case <-ctx.Done():
			s.record(name + ":end")
			return ctx.Err()
		}
	}
	s.record(name + ":end")
	if name == s.fail {
		return errors.ErrUnavailable
	}
	if stream != nil {
		return stream.Done(struct{}{})
	}
	return call.Sent(result)
}

type sendQueueFixture struct {
	channels *channelservice.Service
	router   *gin.Engine
	server   *httptest.Server
	store    *db.Store
}

func newSendQueueFixture(t *testing.T, store *db.Store) *sendQueueFixture {
	t.Helper()
	channels, err := channelservice.New(4, channelservice.ToolConfig{Timeout: 2 * time.Second, TimeoutMax: time.Minute}, store, registrationKey{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = channels.Close() })
	s := &Service{channels: channels, callTimeout: 2 * time.Second}
	router := gin.New()
	s.initChannelRouter(router)
	api := router.Group("/api/v1/channels/:channelID", func(c *gin.Context) {
		c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), &auth.Principal{Kind: auth.LocalAdmin, Subject: "queue-test"}))
		c.Next()
	})
	api.POST("/messages", s.handleSend)
	api.POST("/call", s.handleCallTool)
	channels.SetHandler(router)
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	return &sendQueueFixture{channels: channels, router: router, server: server, store: store}
}

func (f *sendQueueFixture) source(t *testing.T, name string, trace *sendTrace) (base.ChannelID, func()) {
	t.Helper()
	source, err := sdk.New(sdk.Config{MorningURL: f.server.URL, Key: "binding", Info: channelmodel.Info{ChannelType: "queue-fixture", AccountID: name}})
	if err != nil {
		t.Fatal(err)
	}
	if err := source.Handle("message.send", trace.handle); err != nil {
		t.Fatal(err)
	}
	if err := source.Handle("channel.info", func(_ context.Context, call *sdk.Call) error {
		return call.JSON(map[string]string{"displayName": name})
	}); err != nil {
		t.Fatal(err)
	}
	stop := runTaskSource(t, f.channels, source)
	return base.ChannelID(source.ChannelID()), stop
}

// request goes through the real HTTP handlers; only the caller transport is in-process so cancellation is observable without socket timing.
func (f *sendQueueFixture) request(ctx context.Context, id base.ChannelID, path, body string) (base.ToolCallID, <-chan *httptest.ResponseRecorder) {
	callID := base.NewToolCallID()
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/channels/"+string(id)+"/"+path, strings.NewReader(body)).WithContext(ctx)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Call-ID", string(callID))
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, r)
		done <- w
	}()
	return callID, done
}

func (f *sendQueueFixture) send(ctx context.Context, id base.ChannelID, name string, stream, raw bool) (base.ToolCallID, <-chan *httptest.ResponseRecorder) {
	arguments := fmt.Sprintf(`{"sessionID":%q,"contents":[{"type":"text","content":"hello"}]}`, name)
	path, body := "messages", strings.TrimSuffix(arguments, "}")+fmt.Sprintf(`,"stream":%t}`, stream)
	if raw {
		path, body = "call", fmt.Sprintf(`{"name":"message.send","arguments":%s,"stream":%t}`, arguments, stream)
	}
	return f.request(ctx, id, path, body)
}

// queued observes the call log because it is inserted after the arrival order is reserved but before the send slot is available.
func (f *sendQueueFixture) queued(t *testing.T, id base.ToolCallID) {
	t.Helper()
	taskEventually(t, func() bool {
		_, err := f.store.ToolCall(t.Context(), id)
		return err == nil
	})
}

func sentOK(t *testing.T, done <-chan *httptest.ResponseRecorder) {
	t.Helper()
	w := <-done
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"messages"`) {
		t.Fatalf("send response: %d %s", w.Code, w.Body.String())
	}
}

func assertSendOrder(t *testing.T, trace *sendTrace, names ...string) {
	t.Helper()
	want := make([]string, 0, len(names)*2)
	for _, name := range names {
		want = append(want, name+":start", name+":end")
	}
	if got := trace.snapshot(); !slices.Equal(got, want) {
		t.Fatalf("source order/overlap: got %v, want %v", got, want)
	}
}

func TestSendQueueHTTPSerialArrival(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		f := newSendQueueFixture(t, store)
		trace := &sendTrace{started: make(chan string, 3), delay: 200 * time.Millisecond}
		id, _ := f.source(t, "serial", trace)
		_, a := f.send(t.Context(), id, "A", false, false)
		<-trace.started
		bID, b := f.send(t.Context(), id, "B", false, true)
		f.queued(t, bID)
		cID, c := f.send(t.Context(), id, "C", false, false)
		f.queued(t, cID)
		for _, done := range []<-chan *httptest.ResponseRecorder{a, b, c} {
			sentOK(t, done)
		}
		assertSendOrder(t, trace, "A", "B", "C")
	})
}

// An Outbox send queued before an interactive send is served first, so foreground traffic cannot starve it.
func TestSendQueueOutboxFIFOAndNoRate(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		f := newSendQueueFixture(t, store)
		release := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		trace := &sendTrace{started: make(chan string, 7), ended: make(chan time.Time, 7), gates: map[string]chan struct{}{"A": release}}
		id, _ := f.source(t, "fifo", trace)
		_, a := f.send(t.Context(), id, "A", false, false)
		<-trace.started
		outbox := outboxservice.New(store, f.channels, 2*time.Second, nil)
		t.Cleanup(func() { _ = outbox.Close() })
		t.Cleanup(unblock)
		targets := make([]model.OutboxTarget, 5)
		for i := range targets {
			targets[i] = model.OutboxTarget{ChannelID: string(id), SessionID: fmt.Sprintf("bg%d", i)}
		}
		task, err := outbox.CreateTask(t.Context(), model.OutboxDraft{Targets: targets, Candidates: []model.OutboxCandidateDraft{{Contents: []model.OutboxContentItem{{Type: "text", Content: "hello"}}}}, Requested: model.OutboxRequestedDraft, AuthorKind: model.OutboxAuthorPrincipal, AuthorID: "queue-test"})
		if err != nil {
			t.Fatal(err)
		}
		draftDetail, err := outbox.GetTaskWithTargets(t.Context(), task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := outbox.ApproveTask(t.Context(), task.ID, model.OutboxApproveInput{
			ExpectedRevision: draftDetail.Task.Revision,
			RequestID:        "req-fifo-approve",
			CandidateIndex:   0,
			CandidateDigest:  draftDetail.Candidates[0].ContentDigest,
			Approver:         "queue-test",
		}); err != nil {
			t.Fatal(err)
		}
		outbox.Start(t.Context())
		taskEventually(t, func() bool {
			rows, err := f.channels.ToolCalls(t.Context(), model.ToolCallFilter{ChannelID: string(id), Name: "message.send", CallerKind: "internal", CallerID: "outbox"}, model.Page{Limit: 10})
			return err == nil && len(rows) == 1
		})
		interactiveID, interactive := f.send(t.Context(), id, "interactive", false, false)
		f.queued(t, interactiveID)
		start := time.Now()
		deadline := time.NewTimer(time.Second)
		defer deadline.Stop()
		unblock()
		sentOK(t, a)
		sentOK(t, interactive)
		for range 7 {
			select {
			case end := <-trace.ended:
				if elapsed := end.Sub(start); elapsed >= time.Second {
					t.Fatalf("five immediate sends retained a fixed rate at source: %v; trace %v", elapsed, trace.snapshot())
				}
			case <-deadline.C:
				t.Fatalf("five immediate sends did not complete at source within one second: %v", trace.snapshot())
			}
		}
		assertSendOrder(t, trace, "A", "bg0", "interactive", "bg1", "bg2", "bg3", "bg4")
		taskEventually(t, func() bool {
			row, err := outbox.GetTask(t.Context(), task.ID)
			return err == nil && model.IsTerminalOutboxStatus(row.Status)
		})
		row, err := outbox.GetTask(t.Context(), task.ID)
		if err != nil || row.Status != model.OutboxStatusDone {
			t.Fatalf("outbox result: %+v %v", row, err)
		}
	})
}

func TestSendQueueCancellationAndIndependence(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		f := newSendQueueFixture(t, store)
		release := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		trace := &sendTrace{started: make(chan string, 10), gates: map[string]chan struct{}{"A": release}}
		id, _ := f.source(t, "cancel", trace)
		otherTrace := &sendTrace{started: make(chan string, 1)}
		other, _ := f.source(t, "independent", otherTrace)
		t.Cleanup(unblock)
		_, a := f.send(t.Context(), id, "A", true, false)
		<-trace.started
		for _, mode := range []struct{ stream, raw bool }{{false, false}, {true, false}, {false, true}, {true, true}} {
			ctx, cancel := context.WithCancel(t.Context())
			callID, done := f.send(ctx, id, "canceled", mode.stream, mode.raw)
			f.queued(t, callID)
			cancel()
			<-done
			taskEventually(t, func() bool {
				row, err := store.ToolCall(t.Context(), callID)
				return err == nil && row.Status == "failed"
			})
		}
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
		defer cancel()
		_, expired := f.send(ctx, id, "expired", false, false)
		if w := <-expired; w.Code == http.StatusOK {
			t.Fatalf("expired queued send succeeded: %s", w.Body.String())
		}
		_, read := f.request(t.Context(), id, "call", `{"name":"channel.info","arguments":{}}`)
		if w := <-read; w.Code != http.StatusOK {
			t.Fatalf("read waited/failed: %d %s", w.Code, w.Body.String())
		}
		_, y := f.send(t.Context(), other, "Y", false, false)
		sentOK(t, y)
		assertSendOrder(t, otherTrace, "Y")
		bID, b := f.send(t.Context(), id, "B", false, false)
		f.queued(t, bID)
		unblock()
		sentOK(t, a)
		sentOK(t, b)
		assertSendOrder(t, trace, "A", "B")
	})
}

func TestSendQueueTerminalRelease(t *testing.T) {
	t.Parallel()
	for _, terminal := range []string{"failure", "timeout", "disconnect"} {
		t.Run(terminal, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
				f := newSendQueueFixture(t, store)
				release := make(chan struct{})
				unblock := sync.OnceFunc(func() { close(release) })
				trace := &sendTrace{started: make(chan string, 3), gates: map[string]chan struct{}{"A": release}, fail: "A"}
				id, stop := f.source(t, "terminal", trace)
				t.Cleanup(unblock)
				_, a := f.send(t.Context(), id, "A", false, false)
				<-trace.started
				bID, b := f.send(t.Context(), id, "B", terminal == "timeout", terminal == "timeout")
				f.queued(t, bID)
				switch terminal {
				case "failure":
					unblock()
				case "disconnect":
					stop()
				}
				if w := <-a; w.Code == http.StatusOK {
					t.Fatalf("terminal failure succeeded: %s", w.Body.String())
				}
				if terminal == "disconnect" {
					if w := <-b; w.Code == http.StatusOK {
						t.Fatalf("offline queued send succeeded: %s", w.Body.String())
					}
					unblock()
					id, _ = f.source(t, "terminal", trace)
					_, b = f.send(t.Context(), id, "B", false, false)
				}
				w := <-b
				if events := trace.snapshot(); !slices.Contains(events, "B:start") {
					t.Fatalf("queued B did not reach source after %s: %v", terminal, events)
				}
				if terminal == "failure" {
					assertSendOrder(t, trace, "A", "B")
				}
				if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"messages"`) {
					t.Fatalf("send response: %d %s", w.Code, w.Body.String())
				}
			})
		})
	}
}

func TestSendQueueStartedCallsSurviveDisconnect(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		f := newSendQueueFixture(t, store)
		for index, mode := range []struct{ stream, raw bool }{{false, false}, {true, false}, {false, true}, {true, true}} {
			release := make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			trace := &sendTrace{started: make(chan string, 1), gates: map[string]chan struct{}{"A": release}}
			id, stop := f.source(t, fmt.Sprintf("started%d", index), trace)
			t.Cleanup(unblock)
			ctx, cancel := context.WithCancel(t.Context())
			callID, done := f.send(ctx, id, "A", mode.stream, mode.raw)
			<-trace.started
			cancel()
			unblock()
			<-done
			taskEventually(t, func() bool {
				row, err := store.ToolCall(t.Context(), callID)
				return err == nil && row.Status != "running"
			})
			row, err := store.ToolCall(t.Context(), callID)
			if err != nil || row.Status != "succeeded" {
				t.Fatalf("started send canceled: %+v %v", row, err)
			}
			assertSendOrder(t, trace, "A")
			stop()
		}
	})
}
