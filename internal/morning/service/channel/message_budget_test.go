package channel_test

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"net/http"
	"strconv"
	"strings"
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

// budgetSource returns byte-budget-filled message pages, selecting a prefix or a suffix near the anchor by request direction, and records each requested limit.
type budgetSource struct {
	items  []channelclient.MessageResp
	limits []int
}

func (*budgetSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "mock", AccountID: "budget"}, nil
}

func (s *budgetSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, args := channeltest.Call(r)
	if name != channelclient.ToolMessageList {
		http.NotFound(w, r)
		return
	}
	limit, _ := strconv.Atoi(args.Get("limit"))
	if limit < 1 || limit > 500 {
		limit = 100
	}
	s.limits = append(s.limits, limit)
	reverse := args.Get("before") != "" || args.Get("after") == "" && args.Get("start") == ""
	items := s.items
	if len(items) > limit {
		if reverse {
			items = items[len(items)-limit:]
		} else {
			items = items[:limit]
		}
	}
	page := channelclient.MessagePage{Items: items, Total: new(int64(len(s.items)))}
	if len(page.Items) < len(s.items) {
		if reverse {
			page.Pagination.HasMoreBefore, page.Pagination.BeforeCursor = true, "prev"
		} else {
			page.Pagination.HasMoreAfter, page.Pagination.AfterCursor = true, "next"
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.MarshalWrite(w, struct {
		Code string `json:"code"`
		Data any    `json:"data"`
	}{Code: "ok", Data: page})
}

// scriptedBudgetSource returns the next page on each call, simulating source changes between reads that still exceed the budget.
type scriptedBudgetSource struct {
	pages  [][]channelclient.MessageResp
	limits []int
}

func (*scriptedBudgetSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "mock", AccountID: "scripted"}, nil
}

func (s *scriptedBudgetSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, args := channeltest.Call(r)
	if name != channelclient.ToolMessageList {
		http.NotFound(w, r)
		return
	}
	limit, _ := strconv.Atoi(args.Get("limit"))
	if limit < 1 || limit > 500 {
		limit = 100
	}
	s.limits = append(s.limits, limit)
	items := s.pages[min(len(s.limits)-1, len(s.pages)-1)]
	if len(items) > limit {
		items = items[:limit]
	}
	page := channelclient.MessagePage{Items: items, Total: new(int64(len(items)))}
	w.Header().Set("Content-Type", "application/json")
	_ = json.MarshalWrite(w, struct {
		Code string `json:"code"`
		Data any    `json:"data"`
	}{Code: "ok", Data: page})
}

// escapeBudgetItem builds a message of a specified serialized size using control characters, whose JSON escaping expands the body.
func escapeBudgetItem(id string, contentBytes, payloadBytes int, at time.Time) channelclient.MessageResp {
	var payload jsontext.Value
	if payloadBytes > 0 {
		payload = jsontext.Value(`{"x":"` + strings.Repeat("a", payloadBytes) + `"}`)
	}
	return channelclient.MessageResp{ID: id, SessionID: "s", Type: "text", Content: strings.Repeat("\x01", contentBytes), Payload: payload, Time: at}
}

func newBudgetService(t *testing.T, store *db.Store, source channeltest.InfoReader) *channel.Service {
	t.Helper()
	service, err := channel.New(4, channel.ToolConfig{Timeout: time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, store, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { service.Close() })
	channeltest.Connect(t, service, source, nil)
	return service
}

func firstChannelID(t *testing.T, service *channel.Service) base.ChannelID {
	t.Helper()
	channels, err := service.ListChannels(t.Context(), model.Page{Limit: 100})
	if err != nil || len(channels) != 1 {
		t.Fatal(channels, err)
	}
	return channels[0].ID
}

func TestOnlineMessagePageByteBudget(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		nodes := make([]channelclient.SubmessageResp, 4)
		for i := range nodes {
			nodes[i] = channelclient.SubmessageResp{Type: "text", Content: strings.Repeat("x", 240<<10)}
		}
		source := &budgetSource{}
		for i := range 4 {
			source.items = append(source.items, channelclient.MessageResp{
				ID: "m" + strconv.Itoa(i), SessionID: "s", Type: "forward",
				Time: at.Add(time.Duration(i) * time.Second), SubmessageCount: len(nodes),
				Submessages: nodes, Payload: jsontext.Value(`{"forward":{"title":"记录"}}`),
			})
		}
		service := newBudgetService(t, store, source)
		ctx := model.WithToolCaller(t.Context(), "user", "budget-user")
		page, err := service.ListMessages(ctx, firstChannelID(t, service), model.MessageQuery{SessionID: "s", Start: at.Format(time.RFC3339), Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Items) != 4 || page.Pagination.HasMoreAfter || page.Pagination.HasMoreBefore {
			t.Fatalf("online page = %d items %+v", len(page.Items), page.Pagination)
		}
		if len(source.limits) != 1 || source.limits[0] != 10 {
			t.Fatalf("source limits = %v", source.limits)
		}
	})
}

func TestOnlineMessagePagePreservesLargeSourcePage(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		nodes := make([]channelclient.SubmessageResp, 4)
		for i := range nodes {
			nodes[i] = channelclient.SubmessageResp{Type: "text", Content: strings.Repeat("x", 240<<10)}
		}
		small := channelclient.MessageResp{ID: "small", SessionID: "s", Type: "text", Content: "x", Time: at}
		source := &budgetSource{items: []channelclient.MessageResp{small, small, small}}
		for i := range source.items {
			source.items[i].ID += strconv.Itoa(i)
		}
		for i := range 4 {
			source.items = append(source.items, channelclient.MessageResp{
				ID: "large" + strconv.Itoa(i), SessionID: "s", Type: "forward",
				Time: at.Add(time.Duration(i+1) * time.Second), SubmessageCount: len(nodes),
				Submessages: nodes, Payload: jsontext.Value(`{"forward":{"title":"记录"}}`),
			})
		}
		service := newBudgetService(t, store, source)
		ctx := model.WithToolCaller(t.Context(), "user", "budget-user")
		page, err := service.ListMessages(ctx, firstChannelID(t, service), model.MessageQuery{SessionID: "s", Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Items) != 7 || page.Items[0].ID != "small0" || page.Items[6].ID != "large3" {
			t.Fatalf("reverse page = %+v", page.Items)
		}
		for i, want := range []string{"small0", "small1", "small2", "large0", "large1", "large2", "large3"} {
			if page.Items[i].ID != want {
				t.Fatalf("source page item %d = %q, want %q", i, page.Items[i].ID, want)
			}
		}
		if page.Pagination.HasMoreBefore || page.Pagination.HasMoreAfter {
			t.Fatalf("reverse pagination = %+v", page.Pagination)
		}
		if len(source.limits) != 1 || source.limits[0] != 10 {
			t.Fatalf("source limits = %v", source.limits)
		}
	})
}

// TestOnlineMessageRecordTooLarge uses control characters so the escaped item exceeds its limit while the response still fits.
func TestOnlineMessageRecordTooLarge(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		source := &scriptedBudgetSource{pages: [][]channelclient.MessageResp{{escapeBudgetItem("a0", 620000, 0, at)}}}
		service := newBudgetService(t, store, source)
		ctx := model.WithToolCaller(t.Context(), "user", "budget-user")
		_, err := service.ListMessages(ctx, firstChannelID(t, service), model.MessageQuery{SessionID: "s", Start: at.Format(time.RFC3339), Limit: 10})
		if !errors.Is(err, errors.ErrUpstream) {
			t.Fatalf("oversized record was not rejected: %#v", errors.Describe(err))
		}
		tagged, ok := errors.AsType[interface {
			error
			Data() map[string]any
		}](err)
		if !ok || tagged.Data()["reason"] != "record_too_large" {
			t.Fatalf("record error data missing: tagged=%v describe=%#v", ok, errors.Describe(err))
		}
	})
}
