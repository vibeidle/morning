package channel

import (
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
