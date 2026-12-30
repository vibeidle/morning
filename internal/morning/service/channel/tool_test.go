package channel

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
)

func TestToolDirectoryAndTimeout(t *testing.T) {
	t.Parallel()
	channelID := base.NewChannelID()
	service := &Service{toolConfig: ToolConfig{Timeout: 30 * time.Second, TimeoutMax: 600 * time.Second}, tools: map[base.ChannelID]toolCache{channelID: {items: []cachedTool{
		{spec: channelclient.ToolSpec{Name: "custom.alpha", Title: "搜索", Description: "FIRST item", TimeoutSeconds: math.MaxInt}},
		{spec: channelclient.ToolSpec{Name: "custom.beta", Title: "搜索", Description: "second item", TimeoutSeconds: 120}},
	}}}}
	if service.ToolCallTimeout(channelID, "custom.alpha") != 600*time.Second || service.ToolCallTimeout(channelID, "custom.beta") != 120*time.Second || service.ToolCallTimeout(channelID, "missing") != 30*time.Second {
		t.Fatal("incorrect effective timeout")
	}
	items, err := service.SearchTools(t.Context(), channelID, "搜索\u2003first")
	if err != nil || len(items) != 1 || items[0].Name != "custom.alpha" || items[0].Online {
		t.Fatal(items, err)
	}
	value := truncateToolText([]byte(strings.Repeat("汉", 30000)))
	if len(value) > 64<<10 || !utf8.ValidString(value) {
		t.Fatal("unsafe log truncation")
	}
}

func TestTruncateToolTextPreservesPaginationSummary(t *testing.T) {
	t.Parallel()

	t.Run("within limit unchanged", func(t *testing.T) {
		t.Parallel()
		small := []byte(`{"items":[{"id":"1","content":"你好"}],"pagination":{"hasMoreBefore":true,"hasMoreAfter":false,"beforeCursor":"cur_1","afterCursor":"cur_2"}}`)
		if got := truncateToolText(small); got != string(small) {
			t.Fatalf("small payload modified: got len=%d want len=%d", len(got), len(small))
		}
		prefix := `{"items":["`
		suffix := `"],"pagination":{"hasMoreBefore":true}}`
		exact := []byte(prefix + strings.Repeat("a", (64<<10)-len(prefix)-len(suffix)) + suffix)
		if len(exact) != 64<<10 {
			t.Fatalf("exact test fixture size = %d, want %d", len(exact), 64<<10)
		}
		if got := truncateToolText(exact); got != string(exact) {
			t.Fatalf("exact 64 KiB payload modified")
		}
	})

	t.Run("oversized camelCase pagination JSON with multibyte UTF-8", func(t *testing.T) {
		t.Parallel()
		var b strings.Builder
		b.WriteString(`{"items":[`)
		for i := range 400 {
			if i > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, `{"id":"m_%d","content":"%s"}`, i, strings.Repeat("中文消息测试😀", 12))
		}
		b.WriteString(`],"pagination":{"hasMoreBefore":true,"hasMoreAfter":false,"beforeCursor":"cur_123","afterCursor":"cur_456"}}`)
		raw := []byte(b.String())
		if len(raw) < 100<<10 {
			t.Fatalf("fixture size = %d, want >= 100 KiB", len(raw))
		}

		got := truncateToolText(raw)
		if len(got) > 64<<10 {
			t.Fatalf("truncated len = %d, want <= %d", len(got), 64<<10)
		}
		if !utf8.ValidString(got) {
			t.Fatalf("truncated string is not valid UTF-8")
		}
		if !strings.HasPrefix(got, `{"items":[`) {
			t.Fatalf("truncated prefix lost")
		}
		for _, want := range []string{`"hasMoreBefore":true`, `"hasMoreAfter":false`, `"beforeCursor":"cur_123"`, `"afterCursor":"cur_456"`} {
			if !strings.Contains(got, want) {
				t.Fatalf("truncated result missing pagination token %q; tail=%q", want, got[max(0, len(got)-240):])
			}
		}
	})

	t.Run("oversized snake_case pagination JSON compacts whitespace", func(t *testing.T) {
		t.Parallel()
		raw := []byte(`{"items":["` + strings.Repeat("汉", 25000) + `"],"pagination": { "has_more_before": true, "has_more_after": false, "before_cursor": "b_99", "after_cursor": "a_01" }}`)
		got := truncateToolText(raw)
		if len(got) > 64<<10 || !utf8.ValidString(got) {
			t.Fatalf("invalid truncation: len=%d valid=%v", len(got), utf8.ValidString(got))
		}
		wantPagination := `{"has_more_before":true,"has_more_after":false,"before_cursor":"b_99","after_cursor":"a_01"}`
		if !strings.Contains(got, wantPagination) {
			t.Fatalf("truncated result missing compact pagination %q; tail=%q", wantPagination, got[max(0, len(got)-240):])
		}
	})

	t.Run("oversized JSON without top-level pagination stays plain prefix", func(t *testing.T) {
		t.Parallel()
		raw := []byte(`{"items":["` + strings.Repeat("字", 25000) + `"]}`)
		got := truncateToolText(raw)
		if len(got) > 64<<10 || !utf8.ValidString(got) {
			t.Fatalf("invalid truncation: len=%d valid=%v", len(got), utf8.ValidString(got))
		}
		if !strings.HasPrefix(string(raw), got) {
			t.Fatalf("expected plain prefix truncation when pagination is absent")
		}
		if strings.Contains(got, "pagination=") {
			t.Fatalf("unexpected pagination suffix when pagination is absent")
		}
	})

	t.Run("oversized pagination object stays within 64 KiB and valid UTF-8", func(t *testing.T) {
		t.Parallel()
		raw := []byte(`{"items":["` + strings.Repeat("x", 70000) + `"],"pagination":{"hasMoreBefore":true,"beforeCursor":"` + strings.Repeat("游标", 3000) + `"}}`)
		got := truncateToolText(raw)
		if len(got) > 64<<10 || !utf8.ValidString(got) {
			t.Fatalf("invalid truncation for huge pagination: len=%d valid=%v", len(got), utf8.ValidString(got))
		}
		if !strings.Contains(got, `"hasMoreBefore":true`) {
			t.Fatalf("expected leading pagination fields preserved even when cursor is oversized")
		}
	})
}
