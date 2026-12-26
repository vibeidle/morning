package http

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func linkedSendMode(ctx context.Context, f *linkInstance, id base.ChannelID, callID base.ToolCallID, name, path string, stream bool) linkCallResult {
	arguments := fmt.Sprintf(`{"sessionID":%q,"contents":[{"type":"text","content":"hello"}]}`, name)
	body := strings.TrimSuffix(arguments, "}") + fmt.Sprintf(`,"stream":%t}`, stream)
	if path == "call" {
		body = fmt.Sprintf(`{"name":"message.send","arguments":%s,"stream":%t}`, arguments, stream)
	}
	req, err := http.NewRequestWithContext(ctx, "POST", f.server.URL+remotePathForTest(id, path), strings.NewReader(body))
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

func TestLinkSendQueuedCancellation(t *testing.T) {
	t.Parallel()
	testLinkSendCancellation(t, false)
}

func TestLinkSendStartedCancellation(t *testing.T) {
	t.Parallel()
	testLinkSendCancellation(t, true)
}

func testLinkSendCancellation(t *testing.T, started bool) {
	t.Helper()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		for _, hops := range []int{1, 2} {
			for _, path := range []string{"messages", "call"} {
				for _, stream := range []bool{false, true} {
					t.Run(fmt.Sprintf("%dhop/%s/stream=%t", hops, path, stream), func(t *testing.T) {
						a, b := linkPair(t, databasetest.Open(t, h.Backend()))
						id := base.NewToolCallID()
						ownerCanceled := make(chan struct{})
						handler := a.api.LinkHandler()
						a.links.SetChannels(a.channels, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							if r.Header.Get("X-Call-ID") == string(id) {
								context.AfterFunc(r.Context(), func() { close(ownerCanceled) })
							}
							handler.ServeHTTP(w, r)
						}))
						gate := make(chan struct{})
						release := sync.OnceFunc(func() { close(gate) })
						name := "canceled"
						heldName := "held"
						if started {
							name, heldName = "started", "started"
						}
						trace := &sendTrace{started: make(chan string, 3), gates: map[string]chan struct{}{heldName: gate}}
						x := linkedWriter(t, a, trace)
						t.Cleanup(release)
						addHop(t, b, a, linkWriteKey(t, a, x).Key)
						awaitRemoteChannel(t, b, x, true)
						caller := b
						if hops == 2 {
							caller = newLinkInstance(t, databasetest.Open(t, h.Backend()))
							addHop(t, caller, b, b.admin)
							awaitRemoteChannel(t, caller, x, true)
						}
						held := make(chan linkCallResult, 1)
						if !started {
							go func() { held <- linkedSend(t.Context(), a, x, base.NewToolCallID(), heldName) }()
							<-trace.started
						}
						ctx, cancel := context.WithCancel(t.Context())
						defer cancel()
						done := make(chan linkCallResult, 1)
						go func() { done <- linkedSendMode(ctx, caller, x, id, name, path, stream) }()
						if started {
							<-trace.started
						} else {
							awaitLink(t, func() bool {
								row, err := a.channels.ToolCall(t.Context(), id)
								return err == nil && row.Status == "running"
							})
						}
						cancel()
						<-done
						select {
						case <-ownerCanceled:
						case <-time.After(5 * time.Second):
						}
						release()
						if !started {
							requireLinkedSend(t, <-held, 200)
						}
						requireLinkedSend(t, linkedSend(t.Context(), caller, x, base.NewToolCallID(), "after"), 200)
						assertSendOrder(t, trace, heldName, "after")
						awaitLink(t, func() bool {
							row, err := a.channels.ToolCall(t.Context(), id)
							return err == nil && row.Status != "running"
						})
						row, err := a.channels.ToolCall(t.Context(), id)
						want := "failed"
						if started {
							want = "succeeded"
						}
						if err != nil || row.Status != want {
							t.Fatalf("canceled call: %+v %v; want %s", row, err, want)
						}
					})
				}
			}
		}
	})
}
