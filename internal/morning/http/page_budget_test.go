package http

import (
	jsonv1 "encoding/json"
	json "encoding/json/v2"
	"strings"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

func messagePageFixture(items []MessageResp) MessagesResp {
	return MessagesResp{ChannelID: "ch_1", Items: items, Pagination: PaginationResp{HasMoreBefore: false, HasMoreAfter: true, AfterCursor: new("next")}}
}

func TestP17PublicPageWindowFitsFourMiB(t *testing.T) {
	t.Parallel()
	build := func(items []MessageResp) any { return messagePageFixture(items) }
	large := []MessageResp{
		{ID: "a", ChannelID: "ch_1", SessionID: "s", Type: "text", Content: strings.Repeat("a", 2<<20)},
		{ID: "b", ChannelID: "ch_1", SessionID: "s", Type: "text", Content: strings.Repeat("b", 2<<20)},
	}
	if keep := fitItemWindow(build, large, false); keep != 1 {
		t.Fatalf("forward window kept %d items", keep)
	}
	if keep := fitItemWindow(build, large, true); keep != 1 {
		t.Fatalf("reverse window kept %d items", keep)
	}
	empty := []MessageResp{{ID: "a", ChannelID: "ch_1", SessionID: "s", Type: "text"}}
	raw, err := json.Marshal(map[string]any{"code": "ok", "data": messagePageFixture(empty)}, jsonv1.OmitEmptyWithLegacySemantics(true), base.LocalTimes)
	if err != nil {
		t.Fatal(err)
	}
	content := strings.Repeat("a", (4<<20)-len(raw))
	exact := []MessageResp{{ID: "a", ChannelID: "ch_1", SessionID: "s", Type: "text", Content: content}}
	if size := pageResponseSize(build(exact)); size != model.MaxResponseBytes {
		t.Fatalf("fixture size = %d", size)
	}
	if keep := fitItemWindow(build, exact, false); keep != 1 {
		t.Fatalf("exact-boundary page kept %d", keep)
	}
	over := []MessageResp{{ID: "a", ChannelID: "ch_1", SessionID: "s", Type: "text", Content: content + "a"}}
	if keep := fitItemWindow(build, over, false); keep != 0 {
		t.Fatalf("over-boundary single item kept %d", keep)
	}
}
