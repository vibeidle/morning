package channel

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

type streamTransport func(*http.Request) (*http.Response, error)

func (f streamTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestSendMessageStreamSentTimeout verifies this contract: Only remote transport is replaced; timers, frame validation, and call logs use the real implementation.
func TestSendMessageStreamSentTimeout(t *testing.T) {
	databasetest.Serial("synctest bubble owns timers and goroutine lifecycle")
	const timeout = 50 * time.Millisecond
	const sent = "id: 1\nevent: sent\ndata: {\"messages\":[{\"id\":\"m1\",\"sessionID\":\"s\",\"type\":\"text\",\"content\":\"hello\"}]}\n\n"
	const reply = "id: 2\nevent: message\ndata: {\"message\":{\"id\":\"r1\",\"sessionID\":\"s\",\"type\":\"text\",\"content\":\"reply\"}}\n\n"
	const done = "id: 3\nevent: done\ndata: {}\n\n"
	type chunk struct {
		delay time.Duration
		wire  string
	}
	for _, tt := range []struct {
		name           string
		headersAfter   time.Duration
		chunks         []chunk
		callerCanceled bool
		wantTimeout    bool
	}{
		{name: "before_headers", headersAfter: 200 * time.Millisecond, chunks: []chunk{{0, sent}, {0, reply}, {0, done}}, wantTimeout: true},
		{name: "after_sent", chunks: []chunk{{0, sent}, {200 * time.Millisecond, reply}, {0, done}}},
		{name: "headers_before_late_sent", chunks: []chunk{{200 * time.Millisecond, sent}, {0, reply}, {0, done}}, wantTimeout: true},
		{name: "ping_before_late_sent", chunks: []chunk{{0, ": ping\n\n"}, {200 * time.Millisecond, sent}, {0, reply}, {0, done}}, wantTimeout: true},
		{name: "headers_before_timely_sent", chunks: []chunk{{0, ": ping\n\n"}, {25 * time.Millisecond, sent}, {200 * time.Millisecond, reply}, {200 * time.Millisecond, done}}},
		{name: "headers_do_not_restart_budget", headersAfter: 25 * time.Millisecond, chunks: []chunk{{40 * time.Millisecond, sent}, {0, reply}, {0, done}}, wantTimeout: true},
		{name: "first_byte_does_not_restart_budget", chunks: []chunk{{25 * time.Millisecond, ": ping\n\n"}, {40 * time.Millisecond, sent}, {0, reply}, {0, done}}, wantTimeout: true},
		{name: "canceled_caller_timely_sent", callerCanceled: true, chunks: []chunk{{25 * time.Millisecond, sent}, {200 * time.Millisecond, reply}, {200 * time.Millisecond, done}}},
		{name: "canceled_caller_late_sent", callerCanceled: true, chunks: []chunk{{200 * time.Millisecond, sent}, {0, reply}, {0, done}}, wantTimeout: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
				synctest.Test(t, func(t *testing.T) {
					var written chan struct{}
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					transport := streamTransport(func(r *http.Request) (*http.Response, error) {
						written = make(chan struct{})
						if tt.callerCanceled {
							cancel()
						}
						if tt.headersAfter > 0 {
							select {
							case <-r.Context().Done():
								close(written)
								return nil, r.Context().Err()
							case <-time.After(tt.headersAfter):
							}
						}
						reader, writer := io.Pipe()
						go func() {
							defer close(written)
							defer writer.Close()
							stop := context.AfterFunc(r.Context(), func() { _ = writer.CloseWithError(r.Context().Err()) })
							defer stop()
							for _, chunk := range tt.chunks {
								if chunk.delay > 0 {
									select {
									case <-time.After(chunk.delay):
									case <-r.Context().Done():
										return
									}
								}
								if _, err := fmt.Fprint(writer, chunk.wire); err != nil {
									return
								}
							}
						}()
						return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: reader}, nil
					})
					id := base.NewChannelID()
					spec, schema, err := channelclient.CompileTool(channelclient.ToolSpec{Name: channelclient.ToolMessageSend})
					if err != nil {
						t.Fatal(err)
					}
					service := &Service{store: store, toolContext: t.Context(), toolConfig: ToolConfig{Timeout: timeout},
						bindings: map[base.ChannelID]*binding{id: {connecting: true, client: channelclient.New(transport, timeout)}},
						tools:    map[base.ChannelID]toolCache{id: {items: []cachedTool{{spec: spec, schema: schema}}}},
					}
					callID := base.NewToolCallID()
					var frames []model.ToolFrame
					started := time.Now()
					result, err := service.SendMessageStream(ctx, model.DirectSend{CallID: callID, ChannelID: id, SessionID: "s", Contents: []model.OutboxContentItem{{Type: "text", Content: "hello"}}, CallerKind: "internal", CallerID: "probe"}, func(frame model.ToolFrame) error {
						frames = append(frames, frame)
						return nil
					})
					if written != nil {
						<-written
					}
					row, rowErr := store.ToolCall(t.Context(), callID)
					if rowErr != nil {
						t.Fatal(rowErr)
					}
					if tt.wantTimeout {
						if !errors.Is(err, errors.ErrUpstreamTimeout) || len(frames) != 0 || row.Status != "failed" || row.ErrorCode != errors.Describe(errors.ErrUpstreamTimeout).Code {
							t.Fatalf("before sent: elapsed=%v error=%v row=%+v", time.Since(started), err, row)
						}
					} else if err != nil || !strings.Contains(string(result), `"m1"`) || len(frames) != 3 || frames[0].Event != "sent" || frames[1].Event != "message" || frames[2].Event != "done" || row.Status != "succeeded" || !strings.Contains(row.Result, `"frames":3`) {
						t.Fatalf("after sent: result=%s frames=%+v error=%v row=%+v", result, frames, err, row)
					}
				})
			})
		})
	}
}
