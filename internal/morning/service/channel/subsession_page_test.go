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
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type pageSource struct {
	messages []channelclient.MessageResp
}

func (*pageSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "mock", AccountID: "graph"}, nil
}

func (s *pageSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, _ := channeltest.Call(r)
	var data any
	switch name {
	case channelclient.ToolMessageList:
		data = channelclient.MessagePage{Items: s.messages, Pagination: base.Pagination{}}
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

func TestMessageValueKeepsAuthoritativeEmptyArray(t *testing.T) {
	t.Parallel()
	id := base.NewChannelID()
	value, err := channel.MessageValue(channelclient.MessageResp{ID: "m", SessionID: "s", Type: "text", Media: []base.Media{}, Mentions: []base.Mention{}, Subsessions: []channelclient.SubsessionSummary{}}, id, "")
	if err != nil {
		t.Fatal(err)
	}
	if value.Subsessions.IsSQLNull() {
		t.Fatal("empty authoritative array was converted to SQL NULL")
	}
	items, err := value.DecodeSubsessions()
	if err != nil || len(items) != 0 {
		t.Fatalf("decoded subsessions = %v %v", items, err)
	}
}

func TestOnlinePageRejectsDuplicateChildAnchors(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		service, err := channel.New(4, channel.ToolConfig{Timeout: time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { service.Close() })
		at := time.Date(2026, 8, 9, 10, 11, 12, 0, time.UTC)
		summary := []channelclient.SubsessionSummary{{ID: "c", Name: "c", ReplyCount: 1, LastReplyTime: at, CreatedAt: at}}
		source := &pageSource{messages: []channelclient.MessageResp{
			{ID: "m0", SessionID: "s", Type: "text", Media: []base.Media{}, Mentions: []base.Mention{}, Subsessions: summary},
			{ID: "m3", SessionID: "s", Type: "text", Media: []base.Media{}, Mentions: []base.Mention{}, Subsessions: summary},
		}}
		channeltest.Connect(t, service, source, nil)
		id := firstChannelID(t, service)
		ctx := model.WithToolCaller(context.Background(), "user", "graph-user")
		_, err = service.ListMessages(ctx, id, model.MessageQuery{SessionID: "s"})
		if !errors.Is(err, errors.ErrUpstream) {
			t.Fatalf("duplicate anchors error = %v, want upstream", err)
		}
		if reason := channel.SourceData(err)["reason"]; reason != "invalid_subsession_graph" {
			t.Fatalf("reason = %v", reason)
		}
	})
}

func TestOnlinePageRejectsThreadCycle(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		service, err := channel.New(4, channel.ToolConfig{Timeout: time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { service.Close() })
		at := time.Date(2026, 9, 10, 11, 12, 13, 0, time.UTC)
		source := &pageSource{messages: []channelclient.MessageResp{
			{ID: "m1", SessionID: "s", SubsessionID: "c1", Type: "text", Media: []base.Media{}, Mentions: []base.Mention{}, Subsessions: []channelclient.SubsessionSummary{{ID: "c2", CreatedAt: at}}},
			{ID: "m2", SessionID: "s", SubsessionID: "c2", Type: "text", Media: []base.Media{}, Mentions: []base.Mention{}, Subsessions: []channelclient.SubsessionSummary{{ID: "c1", CreatedAt: at}}},
		}}
		channeltest.Connect(t, service, source, nil)
		id := firstChannelID(t, service)
		ctx := model.WithToolCaller(context.Background(), "user", "graph-user")
		if _, err := service.ListMessages(ctx, id, model.MessageQuery{SessionID: "s"}); !errors.Is(err, errors.ErrUpstream) {
			t.Fatalf("thread cycle error = %v, want upstream", err)
		}
	})
}
