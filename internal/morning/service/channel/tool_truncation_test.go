package channel_test

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
)

type largeMessageListSource struct {
	account string
	payload string
}

func (s *largeMessageListSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "mock", AccountID: s.account, SelfID: "self"}, nil
}

func (*largeMessageListSource) ToolNames() []string {
	return []string{channelclient.ToolMessageList}
}

func (s *largeMessageListSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, _ := channeltest.Call(r)
	if name != channelclient.ToolMessageList {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"code":"ok","data":` + s.payload + `}`))
}

func TestFinishToolCallTruncatesLargeMessageListWithPaginationSummary(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		manager, err := channelservice.New(4, channelservice.ToolConfig{Timeout: 5 * time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 1000}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer manager.Close()

		var payload strings.Builder
		payload.WriteString(`{"items":[`)
		for i := range 400 {
			if i > 0 {
				payload.WriteByte(',')
			}
			fmt.Fprintf(&payload, `{"id":"msg_%03d","session_id":"s1","sender_id":"u1","type":"text","content":"%s","timestamp":1700000000000}`, i, strings.Repeat("中文历史记录摘要", 12))
		}
		payload.WriteString(`],"pagination":{"has_more_before":true,"has_more_after":false,"before_cursor":"cur_123","after_cursor":"cur_456"}}`)
		rawPayload := payload.String()
		if len(rawPayload) < 100<<10 {
			t.Fatalf("raw payload size = %d, want >= 100 KiB", len(rawPayload))
		}

		src := &largeMessageListSource{account: "large-message-list", payload: rawPayload}
		var ch model.Channel
		channeltest.Connect(t, manager, src, func(ctx context.Context, info model.Channel) (model.Channel, error) {
			ch, err = store.SaveInfo(ctx, info)
			return ch, err
		})

		callID := base.NewToolCallID()
		rawResult, err := manager.CallTool(t.Context(), model.ToolInvocation{
			CallID:     callID,
			ChannelID:  ch.ID,
			Name:       channelclient.ToolMessageList,
			Arguments:  jsontext.Value(`{"sessionID":"s1"}`),
			CallerKind: "apikey",
			CallerID:   "test-caller",
		}, nil)
		if err != nil {
			t.Fatalf("CallTool: %v", err)
		}
		if len(rawResult) < 100<<10 {
			t.Fatalf("CallTool returned truncated raw result len=%d, want >= 100 KiB", len(rawResult))
		}

		row, err := store.ToolCall(t.Context(), callID)
		if err != nil {
			t.Fatalf("store.ToolCall: %v", err)
		}
		if row.Status != "succeeded" {
			t.Fatalf("row.Status = %q, want succeeded", row.Status)
		}
		if row.ResultSize != int64(len(rawResult)) {
			t.Fatalf("row.ResultSize = %d, want %d", row.ResultSize, len(rawResult))
		}
		if len(row.Result) > 64<<10 {
			t.Fatalf("persisted row.Result len = %d, want <= %d", len(row.Result), 64<<10)
		}
		if !utf8.ValidString(row.Result) {
			t.Fatalf("persisted row.Result is not valid UTF-8")
		}
		for _, want := range []string{`"has_more_before":true`, `"has_more_after":false`, `"before_cursor":"cur_123"`, `"after_cursor":"cur_456"`} {
			if !strings.Contains(row.Result, want) {
				t.Fatalf("persisted row.Result missing pagination token %q; tail=%q", want, row.Result[max(0, len(row.Result)-240):])
			}
		}
	})
}
