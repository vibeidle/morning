package channel_test

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"testing"
	"time"

	channelclient "github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/morning/transcript"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
)

type emptyMiddlePageSource struct {
	sameTime time.Time
}

func (*emptyMiddlePageSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "mock", AccountID: "empty-middle", SelfID: "self"}, nil
}

func (*emptyMiddlePageSource) ToolNames() []string {
	return []string{channelclient.ToolMessageList, channelclient.ToolSubmessageList}
}

func (s *emptyMiddlePageSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, args := channeltest.Call(r)
	var data any
	switch name {
	case channelclient.ToolMessageList:
		sessionID := args.Get("sessionID")
		switch args.Get("before") {
		case "END":
			data = channelclient.MessagePage{
				Items: []channelclient.MessageResp{{
					ID:        "1000",
					SessionID: sessionID,
					SenderID:  "u1",
					Time:      s.sameTime,
					Type:      "text",
					Content:   "second same-second msg",
				}},
				Pagination: base.Pagination{HasMoreBefore: true, BeforeCursor: "b2"},
			}
		case "b2":
			data = channelclient.MessagePage{
				Items:      []channelclient.MessageResp{},
				Pagination: base.Pagination{HasMoreBefore: true, BeforeCursor: "b1"},
			}
		case "b1":
			data = channelclient.MessagePage{
				Items: []channelclient.MessageResp{{
					ID:        "999",
					SessionID: sessionID,
					SenderID:  "u1",
					Time:      s.sameTime,
					Type:      "text",
					Content:   "first same-second msg",
				}},
				Pagination: base.Pagination{HasMoreBefore: false},
			}
		default:
			data = channelclient.MessagePage{Items: []channelclient.MessageResp{}}
		}
	case channelclient.ToolSubmessageList:
		data = channelclient.SubmessagePage{Items: []channelclient.SubmessageResp{}}
	default:
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.MarshalWrite(w, struct {
		Code string `json:"code"`
		Data any    `json:"data"`
	}{Code: "ok", Data: data})
}

func TestLiveChannelEmptyBackwardPagePreservesCrossPageSameSecondOrderThroughWindow(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		svc, err := channel.New(4, channel.ToolConfig{
			Timeout:        2 * time.Second,
			TimeoutMax:     60 * time.Second,
			RetentionDays:  7,
			RetentionCount: 1000,
		}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { svc.Close() })

		sameSec := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
		channeltest.Connect(t, svc, &emptyMiddlePageSource{sameTime: sameSec}, nil)

		channels, err := svc.ListChannels(t.Context(), model.Page{Limit: 10})
		if err != nil || len(channels) != 1 {
			t.Fatalf("ListChannels: %+v %v", channels, err)
		}
		chID := channels[0].ID

		ctx := model.WithToolCaller(t.Context(), "test", "w1b")
		got, err := transcript.Window(ctx, svc, chID, model.MessageQuery{
			SessionID: "tg_room",
			Start:     sameSec.Add(-time.Minute).Format(time.RFC3339Nano),
			End:       sameSec.Add(time.Minute).Format(time.RFC3339Nano),
		}, 0)
		if err != nil {
			t.Fatalf("transcript.Window over live channel.Service failed: %v", err)
		}
		if got.Coverage == nil || !got.Coverage.Complete {
			t.Fatalf("expected coverage.complete=true, got %+v", got.Coverage)
		}
		if len(got.Messages) != 2 || got.Messages[0].ID != "999" || got.Messages[1].ID != "1000" {
			t.Fatalf("expected [999, 1000] across empty middle page, got %+v", got.Messages)
		}
	})
}
