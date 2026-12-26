package http

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	outboxservice "github.com/vibeidle/morning/internal/morning/service/outbox"
	sdk "github.com/vibeidle/morning/pkg/channel"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

func linkedWriter(t *testing.T, a *linkInstance, trace *sendTrace) base.ChannelID {
	t.Helper()
	source := fileSDK(t, a, nil, false)
	spec, _ := channelmodel.StandardTool("message.send")
	spec.TimeoutSeconds = 5
	if err := source.Tool(spec, trace.handle); err != nil {
		t.Fatal(err)
	}
	if err := source.Handle("channel.info", func(_ context.Context, call *sdk.Call) error {
		return call.JSON(map[string]string{"displayName": "writer"})
	}); err != nil {
		t.Fatal(err)
	}
	runFileSDK(t, a, source)
	return base.ChannelID(source.ChannelID())
}

func linkWriteKey(t *testing.T, f *linkInstance, id base.ChannelID) *model.APIKey {
	t.Helper()
	k, err := f.keys.Create(t.Context(), &model.APIKey{Name: "writer", ChannelPermissions: permissionJSON(t, false, string(id))})
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func awaitWriteTool(t *testing.T, f *linkInstance, id base.ChannelID, write bool) {
	t.Helper()
	awaitLink(t, func() bool {
		raw := f.request(t, "GET", remotePathForTest(id, "tools"), f.admin, "", 200)
		return strings.Contains(string(raw), `"message.send"`) == write && strings.Contains(string(raw), `"channel.info"`)
	})
}

type linkCallResult struct {
	status int
	body   string
	err    error
}

func linkedSend(ctx context.Context, f *linkInstance, id base.ChannelID, callID base.ToolCallID, session string) linkCallResult {
	body := fmt.Sprintf(`{"sessionID":%q,"contents":[{"type":"text","content":"hello"}]}`, session)
	req, err := http.NewRequestWithContext(ctx, "POST", f.server.URL+remotePathForTest(id, "messages"), strings.NewReader(body))
	if err != nil {
		return linkCallResult{err: err}
	}
	req.Header.Set("Authorization", "Bearer "+f.admin)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Call-ID", string(callID))
	res, err := f.server.Client().Do(req)
	if err != nil {
		return linkCallResult{err: err}
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	return linkCallResult{res.StatusCode, string(data), err}
}
func requireLinkedSend(t *testing.T, got linkCallResult, status int) {
	t.Helper()
	if got.err != nil || got.status != status {
		t.Fatalf("send = %d %s %v; want %d", got.status, got.body, got.err, status)
	}
	if status == 200 && !strings.Contains(got.body, `"messages"`) {
		t.Fatalf("missing sent result: %s", got.body)
	}
}

func TestLinkWritesSerialAndDuplicate(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b, c := linkTriple(t, h)
		trace := &sendTrace{delay: 200 * time.Millisecond}
		x := linkedWriter(t, a, trace)
		addHop(t, b, a, linkWriteKey(t, a, x).Key)
		awaitRemoteChannel(t, b, x, true)
		key, err := b.keys.Create(t.Context(), &model.APIKey{Name: "all write", AllChannels: true})
		if err != nil {
			t.Fatal(err)
		}
		addHop(t, c, b, key.Key)
		awaitRemoteChannel(t, c, x, true)
		awaitWriteTool(t, c, x, true)
		ids := []base.ToolCallID{base.NewToolCallID(), base.NewToolCallID(), base.NewToolCallID(), base.NewToolCallID()}
		results := make(chan linkCallResult, 4)
		var wg sync.WaitGroup
		for i, id := range ids {
			f := c
			if i == 3 {
				f = a
			}
			wg.Go(func() { results <- linkedSend(t.Context(), f, x, id, fmt.Sprintf("s%d", i)) })
		}
		wg.Wait()
		close(results)
		for result := range results {
			requireLinkedSend(t, result, 200)
		}
		events := trace.snapshot()
		if len(events) != 8 {
			t.Fatalf("source deliveries: %v", events)
		}
		for i := 0; i < len(events); i += 2 {
			if strings.TrimSuffix(events[i], ":start")+":end" != events[i+1] {
				t.Fatalf("overlapping sends: %v", events)
			}
		}
		for _, f := range []*linkInstance{a, b, c} {
			rows, err := f.channels.ToolCalls(t.Context(), model.ToolCallFilter{ChannelID: string(x), Name: "message.send"}, model.Page{Limit: 10})
			if err != nil {
				t.Fatal(err)
			}
			want := 3
			if f == a {
				want = 4
			}
			if len(rows) != want {
				t.Fatalf("call logs = %d, want %d: %+v", len(rows), want, rows)
			}
			for _, id := range ids[:want] {
				found := 0
				for _, row := range rows {
					if row.ID == id {
						found++
						if row.Status != "succeeded" {
							t.Fatalf("call result: %+v", row)
						}
					}
				}
				if found != 1 {
					t.Fatalf("call ID %s occurs %d times", id, found)
				}
			}
		}
		requireLinkedSend(t, linkedSend(t.Context(), c, x, ids[0], "duplicate"), 409)
		requireLinkedSend(t, linkedSend(t.Context(), c, x, ids[3], "duplicate"), 409)
		addHop(t, c, a, linkWriteKey(t, a, x).Key)
		awaitLink(t, func() bool {
			for _, row := range c.links.RemoteCatalog() {
				if row.Channel.ID == x {
					return row.Degree == 1
				}
			}
			return false
		})
		requireLinkedSend(t, linkedSend(t.Context(), c, x, ids[0], "duplicate"), 409)
		duplicate := linkedSend(t.Context(), a, x, ids[0], "duplicate")
		_, err = a.channels.CallTool(t.Context(), model.ToolInvocation{CallID: ids[0], ChannelID: x, Name: "message.send", Arguments: []byte(`{"sessionID":"internal-repeat","contents":[{"type":"text","content":"repeat"}]}`), CallerKind: "internal", CallerID: "fixture"}, nil)
		if events := trace.snapshot(); len(events) != 8 {
			t.Fatalf("duplicate executed: source boundaries = %d, want 8: %v", len(events), events)
		}
		requireLinkedSend(t, duplicate, 409)
		if !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("internal repeated ID = %v", err)
		}
	})
}

func TestLinkWriteDisconnectedGrantNotAdvertised(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"live", "revoked"} {
		t.Run(state, func(t *testing.T) {
			databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
				a := newLinkInstance(t, h)
				accepted := make(chan net.Conn, 1)
				a.server.Config.ConnState = func(conn net.Conn, state http.ConnState) {
					if state == http.StateHijacked {
						accepted <- conn
					}
				}
				bh := databasetest.Open(t, h.Backend())
				b := newLinkInstance(t, bh)
				c := newLinkInstance(t, databasetest.Open(t, h.Backend()))
				var armed atomic.Bool
				entered, release := make(chan struct{}), make(chan struct{})
				t.Cleanup(func() { close(release) })
				if err := bh.Write().Callback().Update().Before("gorm:update").Register("test:447-snapshot", func(tx *gorm.DB) {
					if tx.Statement.Table == "channels" && auth.FromContext(tx.Statement.Context) == nil && armed.CompareAndSwap(true, false) {
						close(entered)
						select {
						case <-tx.Statement.Context.Done():
						case <-release:
						}
					}
				}); err != nil {
					t.Fatal(err)
				}
				trace := &sendTrace{}
				x := linkedWriter(t, a, trace)
				key := linkWriteKey(t, a, x)
				ownerID := addHop(t, b, a, key.Key)
				var linkConn net.Conn
				select {
				case linkConn = <-accepted:
				case <-time.After(5 * time.Second):
					t.Fatal("link connection was not captured")
				}
				awaitRemoteChannel(t, b, x, true)
				requireLinkedSend(t, linkedSend(t.Context(), b, x, base.NewToolCallID(), "allowed"), 200)
				relayID := addHop(t, a, b, b.admin)
				a.request(t, "PUT", "/api/v1/remotes/"+relayID+"/shares", a.admin, fmt.Sprintf(`{"channelPermissions":[{"channelID":%q,"readOnly":true}]}`, x), 200)
				awaitLink(t, func() bool { return len(remoteRow(b.list(t), ownerID).ReceivedChannelIDs) == 1 })
				if state == "revoked" {
					armed.Store(true)
					select {
					case <-entered:
					case <-time.After(5 * time.Second):
						t.Fatal("snapshot did not reach storage")
					}
					a.request(t, "PUT", "/api/v1/apikeys/"+string(key.ID), a.admin, `{"status":2}`, 200)
					if err := linkConn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
						t.Fatal(err)
					}
					awaitLink(t, func() bool {
						row := remoteRow(b.list(t), ownerID)
						return !row.OutboundConnected && row.InboundConnected
					})
				}
				localTools := b.request(t, "GET", remotePathForTest(x, "tools"), b.admin, "", 200)
				if !strings.Contains(string(localTools), `"message.send"`) {
					t.Fatalf("cached write declaration missing: %s", localTools)
				}
				addHop(t, c, b, b.admin)
				awaitRemoteChannel(t, c, x, true)
				tools := c.request(t, "GET", remotePathForTest(x, "tools"), c.admin, "", 200)
				write := state == "live"
				if strings.Contains(string(tools), `"message.send"`) != write || !strings.Contains(string(tools), `"channel.info"`) {
					t.Fatalf("new instance write advertisement = %s; want write=%t and channel.info", tools, write)
				}
				if write {
					requireLinkedSend(t, linkedSend(t.Context(), c, x, base.NewToolCallID(), "downstream"), 200)
					assertSendOrder(t, trace, "allowed", "downstream")
				} else {
					requireLinkedSend(t, linkedSend(t.Context(), c, x, base.NewToolCallID(), "denied"), 403)
					assertSendOrder(t, trace, "allowed")
				}
			})
		})
	}
}

// gatedWriteRequest pauses after tool validation but before the real route lookup.
type gatedWriteRequest struct {
	channelservice.RemoteChannels
	entered chan struct{}
	release <-chan struct{}
}

func (g gatedWriteRequest) RemoteRequest(ctx context.Context, id base.ChannelID, tool string, r *http.Request) (*http.Response, error) {
	if tool == "message.send" {
		select {
		case g.entered <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		select {
		case <-g.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return g.RemoteChannels.RemoteRequest(ctx, id, tool, r)
}

func pauseLinkedSend(t *testing.T, relay, caller *linkInstance, id base.ChannelID) (<-chan linkCallResult, func()) {
	t.Helper()
	entered, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	t.Cleanup(resume)
	relay.channels.SetRemotes(gatedWriteRequest{relay.links, entered, release})
	result := make(chan linkCallResult, 1)
	go func() { result <- linkedSend(t.Context(), caller, id, base.NewToolCallID(), "denied") }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("write did not reach route lookup")
	}
	return result, resume
}

func TestLinkWritesPermissionsAtEveryHop(t *testing.T) {
	t.Parallel()
	for _, hop := range []string{"owner", "relay"} {
		t.Run(hop, func(t *testing.T) {
			databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
				a, b, c := linkTriple(t, h)
				trace := &sendTrace{started: make(chan string, 2)}
				x := linkedWriter(t, a, trace)
				gate := &gatedAdvertisements{Channels: a.channels}
				a.links.SetChannels(gate, a.api.LinkHandler())
				ka := linkWriteKey(t, a, x)
				addHop(t, b, a, ka.Key)
				awaitRemoteChannel(t, b, x, true)
				kb := linkWriteKey(t, b, x)
				addHop(t, c, b, kb.Key)
				awaitRemoteChannel(t, c, x, true)
				awaitWriteTool(t, c, x, true)
				requireLinkedSend(t, linkedSend(t.Context(), c, x, base.NewToolCallID(), "allowed"), 200)
				owner, key := a, ka
				if hop == "relay" {
					owner, key = b, kb
				}
				var pending <-chan linkCallResult
				var resume func()
				func() {
					gate.mu.Lock()
					defer gate.mu.Unlock()
					owner.request(t, "PUT", "/api/v1/apikeys/"+string(key.ID), owner.admin, fmt.Sprintf(`{"channelPermissions":[{"channelID":%q,"readOnly":true}]}`, x), 200)
					if hop == "owner" {
						pending, resume = pauseLinkedSend(t, b, c, x)
					}
				}()
				if pending != nil {
					awaitWriteTool(t, b, x, false)
					resume()
					requireLinkedSend(t, <-pending, 403)
				} else {
					requireLinkedSend(t, linkedSend(t.Context(), c, x, base.NewToolCallID(), "denied"), 403)
				}
				awaitWriteTool(t, c, x, false)
				requireLinkedSend(t, linkedSend(t.Context(), c, x, base.NewToolCallID(), "denied"), 403)
				assertSendOrder(t, trace, "allowed")
			})
		})
	}
}

func TestLinkWriteOfflineBeforeDispatch(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b, c := linkTriple(t, h)
		trace := &sendTrace{}
		x := linkedWriter(t, a, trace)
		owner := addHop(t, b, a, linkWriteKey(t, a, x).Key)
		awaitRemoteChannel(t, b, x, true)
		addHop(t, c, b, b.admin)
		awaitRemoteChannel(t, c, x, true)
		awaitWriteTool(t, c, x, true)
		pending, resume := pauseLinkedSend(t, b, c, x)
		b.request(t, "POST", "/api/v1/remotes/"+owner+"/disconnect", b.admin, "", 200)
		awaitRemoteChannel(t, b, x, false)
		resume()
		requireLinkedSend(t, <-pending, 503)
		if events := trace.snapshot(); len(events) != 0 {
			t.Fatalf("offline write executed: %v", events)
		}
	})
}

func TestLinkWritesShares(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b, c := linkTriple(t, h)
		trace := &sendTrace{started: make(chan string, 2)}
		x := linkedWriter(t, a, trace)
		key, err := b.keys.Create(t.Context(), &model.APIKey{Name: "share", MorningAccess: true})
		if err != nil {
			t.Fatal(err)
		}
		remote := addHop(t, a, b, key.Key)
		set := func(readOnly bool) {
			a.request(t, "PUT", "/api/v1/remotes/"+remote+"/shares", a.admin, fmt.Sprintf(`{"channelPermissions":[{"channelID":%q,"readOnly":%t}]}`, x, readOnly), 200)
		}
		set(true)
		awaitRemoteChannel(t, b, x, true)
		addHop(t, c, b, b.admin)
		awaitRemoteChannel(t, c, x, true)
		for _, f := range []*linkInstance{b, c} {
			awaitWriteTool(t, f, x, false)
			requireLinkedSend(t, linkedSend(t.Context(), f, x, base.NewToolCallID(), "denied"), 403)
		}
		set(false)
		awaitWriteTool(t, c, x, true)
		requireLinkedSend(t, linkedSend(t.Context(), c, x, base.NewToolCallID(), "shared"), 200)
		set(true)
		requireLinkedSend(t, linkedSend(t.Context(), c, x, base.NewToolCallID(), "revoked"), 403)
		awaitWriteTool(t, c, x, false)
		assertSendOrder(t, trace, "shared")
	})
}

func TestLinkWritesOutboxAttachment(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a := newFileLinkInstance(t, h)
		b := newFileLinkInstance(t, databasetest.Open(t, h.Backend()))
		c := newFileLinkInstance(t, databasetest.Open(t, h.Backend()))
		source := fileSDK(t, a, nil, false)
		received := make(chan string, 2)
		if err := source.Handle("message.send", func(ctx context.Context, call *sdk.Call) error {
			var request channelmodel.SendRequest
			if err := json.Unmarshal(call.Arguments, &request); err != nil {
				return err
			}
			reader, _, err := source.OpenFile(ctx, request.Contents[0].Content, nil)
			if err != nil {
				return err
			}
			defer reader.Close()
			data, err := io.ReadAll(reader)
			if err != nil {
				return err
			}
			received <- string(data)
			return call.Sent(channelmodel.SendResult{Messages: []channelmodel.Message{{ID: "sent", SessionID: request.SessionID, Type: "file", Content: request.Contents[0].Content}}})
		}); err != nil {
			t.Fatal(err)
		}
		runFileSDK(t, a, source)
		x := base.ChannelID(source.ChannelID())
		addHop(t, b, a, linkWriteKey(t, a, x).Key)
		awaitRemoteChannel(t, b, x, true)
		addHop(t, c, b, b.admin)
		awaitRemoteChannel(t, c, x, true)
		file, err := c.files.Upload(t.Context(), &model.File{Name: "attachment.txt"}, strings.NewReader(linkedFileBytes))
		if err != nil {
			t.Fatal(err)
		}
		outbox := outboxservice.New(c.store, c.channels, 5*time.Second, nil)
		t.Cleanup(func() { _ = outbox.Close() })
		outbox.Start(t.Context())
		task, err := outbox.CreateTask(t.Context(), model.OutboxDraft{Targets: []model.OutboxTarget{{ChannelID: string(x), SessionID: "s1"}}, Candidates: []model.OutboxCandidateDraft{{Contents: []model.OutboxContentItem{{Type: "file", Content: "media://" + string(file.ID)}}}}, Requested: model.OutboxRequestedDraft, AuthorKind: model.OutboxAuthorPrincipal, AuthorID: "fixture"})
		if err != nil {
			t.Fatal(err)
		}
		if task.Status != model.OutboxStatusDraft {
			t.Fatalf("approval bypassed: %+v", task)
		}
		select {
		case data := <-received:
			t.Fatalf("sent before approval: %s", data)
		default:
		}
		draftDetail, err := outbox.GetTaskWithTargets(t.Context(), task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := outbox.ApproveTask(t.Context(), task.ID, model.OutboxApproveInput{
			ExpectedRevision: draftDetail.Task.Revision,
			RequestID:        "req-link-approve",
			CandidateIndex:   0,
			CandidateDigest:  draftDetail.Candidates[0].ContentDigest,
			Approver:         "fixture",
		}); err != nil {
			t.Fatal(err)
		}
		awaitLink(t, func() bool {
			row, err := outbox.GetTask(t.Context(), task.ID)
			return err == nil && model.IsTerminalOutboxStatus(row.Status)
		})
		detail, err := outbox.GetTaskWithTargets(t.Context(), task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if detail.Task.Status != model.OutboxStatusDone {
			t.Fatalf("remote outbox: %+v", detail)
		}
		select {
		case data := <-received:
			if data != linkedFileBytes {
				t.Fatalf("attachment bytes = %q", data)
			}
		default:
			t.Fatal("owner did not receive attachment")
		}
		select {
		case data := <-received:
			t.Fatalf("duplicate send: %s", data)
		default:
		}
		for _, f := range []*linkInstance{a, b, c} {
			rows, err := f.channels.ToolCalls(t.Context(), model.ToolCallFilter{ChannelID: string(x), Name: "message.send"}, model.Page{Limit: 10})
			if err != nil || len(rows) != 1 || string(rows[0].ID) != detail.Targets[0].CallID {
				t.Fatalf("outbox call log: %+v %v", rows, err)
			}
		}
	})
}

func TestLinkWriteRouteFailureDoesNotReplay(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b, c := linkTriple(t, h)
		gate := make(chan struct{})
		release := sync.OnceFunc(func() { close(gate) })
		trace := &sendTrace{started: make(chan string, 2), gates: map[string]chan struct{}{"once": gate}}
		x := linkedWriter(t, a, trace)
		t.Cleanup(release)
		addHop(t, b, a, linkWriteKey(t, a, x).Key)
		awaitRemoteChannel(t, b, x, true)
		via := addHop(t, c, b, b.admin)
		awaitRemoteChannel(t, c, x, true)
		id := base.NewToolCallID()
		result := make(chan linkCallResult, 1)
		go func() { result <- linkedSend(t.Context(), c, x, id, "once") }()
		select {
		case <-trace.started:
		case <-time.After(5 * time.Second):
			t.Fatal("write did not reach owner")
		}
		addHop(t, c, a, a.admin)
		awaitLink(t, func() bool {
			for _, row := range c.links.RemoteCatalog() {
				if row.Channel.ID == x {
					return row.Degree == 1
				}
			}
			return false
		})
		c.request(t, "DELETE", "/api/v1/remotes/"+via, c.admin, "", 200)
		var got linkCallResult
		select {
		case got = <-result:
		case <-time.After(5 * time.Second):
			t.Fatal("failed route did not return")
		}
		if got.err != nil || got.status == 200 || !strings.Contains(got.body, "native operation may have executed") {
			t.Fatalf("uncertain write: %+v", got)
		}
		release()
		awaitLink(t, func() bool {
			row, err := a.channels.ToolCall(t.Context(), id)
			return err == nil && row.Status == "succeeded"
		})
		requireLinkedSend(t, linkedSend(t.Context(), a, x, id, "repeat"), 409)
		assertSendOrder(t, trace, "once")
		requireLinkedSend(t, linkedSend(t.Context(), c, x, base.NewToolCallID(), "admin"), 200)
		assertSendOrder(t, trace, "once", "admin")
	})
}
