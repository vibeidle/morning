package cli

import (
	"bytes"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/morningcli/ipc"
	"github.com/vibeidle/morning/internal/morningcli/platform"
	"github.com/vibeidle/morning/internal/morningcli/route"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
)

func TestTurnHeadlineEnglishSummary(t *testing.T) {
	t.Parallel()
	base := turnSummary{DurationMS: 72_000}
	stats := func(tools, failed float64, kinds map[string]float64) *turnStats {
		return &turnStats{Tools: tools, FailedTools: failed, Kinds: kinds}
	}
	tests := []struct {
		name   string
		turn   turnSummary
		status string
		want   string
	}{
		{"kinds in fixed order", turnSummary{DurationMS: 72_000, Stats: stats(13, 0, map[string]float64{"command": 3, "read": 10})}, "succeeded", "Processed 1m12s · Items read: 10, Commands run: 3"},
		{"total without kinds", turnSummary{DurationMS: 72_000, Stats: stats(13, 0, nil)}, "succeeded", "Processed 1m12s · Tool calls: 13"},
		{"failed tools", turnSummary{DurationMS: 72_000, Stats: stats(2, 1, map[string]float64{"edit": 2})}, "failed", "Processing failed 1m12s · Items edited: 2 (1 failed)"},
		{"changed files", turnSummary{DurationMS: 72_000, ChangedFileCount: 3}, "succeeded", "Processed 1m12s · Files changed: 3"},
		{"canceled", base, "canceled", "Canceled 1m12s"},
		{"interrupted", base, "interrupted", "Interrupted 1m12s"},
		{"running", base, "running", "Processing"},
		{"unknown status", base, "", ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := turnHeadline(test.turn, test.status); got != test.want {
				t.Fatalf("turnHeadline = %q, want %q", got, test.want)
			}
		})
	}
}

func TestTurnFormattersMatchWeb(t *testing.T) {
	t.Parallel()
	for ms, want := range map[float64]string{9_400: "9s", 65_000: "1m05s", 3_720_000: "1h02m", -5: "0s"} {
		if got := formatSpan(ms); got != want {
			t.Fatalf("formatSpan(%v) = %q, want %q", ms, got, want)
		}
	}
	if got := formatClock(23_900); got != "0:23" {
		t.Fatalf("formatClock = %q", got)
	}
	for n, want := range map[float64]string{999: "999", 1_234: "1.2k", 9_950: "9.9k", 1_250: "1.3k", 1_350: "1.4k", 97_400: "97k", 1_500_000: "1.5M"} {
		if got := tokenText(n); got != want {
			t.Fatalf("tokenText(%v) = %q, want %q", n, got, want)
		}
	}
}

func TestTurnLineRunningUsesInjectedClock(t *testing.T) {
	t.Parallel()
	payload := jsontext.Value(`{"turn":{"startedAt":"2026-01-01T00:00:00Z","durationMs":1000}}`)
	now := time.Date(2026, 1, 1, 0, 2, 5, 0, time.UTC)
	if got := turnLine(payload, "running", now); got != "Processing 2:05" {
		t.Fatalf("running line = %q", got)
	}
	payload = jsontext.Value(`{"turn":{"startedAt":"2026-01-01T00:00:00Z","durationMs":600000}}`)
	if got := turnLine(payload, "running", now); got != "Processing 10:00" {
		t.Fatalf("running line = %q", got)
	}
	payload = jsontext.Value(`{"turn":{"durationMs":610000,"usage":{"total":97400},"stats":{"tools":28,"kinds":{"read":1,"edit":2,"command":25}},"changedFileCount":0}}`)
	if got := turnLine(payload, "succeeded", now); got != "Processed 10m10s · Items read: 1, Items edited: 2, Commands run: 25 · 97k tokens" {
		t.Fatalf("finished line = %q", got)
	}
}

func TestRenderMessageAssistantTurn(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 3, 4, 18, 45, 22, 0, time.Local)
	item := channelmodel.Message{
		ID: "m1", SessionID: "s1", SenderID: "assistant", SenderName: "model-x", Time: at, Status: "succeeded",
		Content:         "line one\nline two",
		Payload:         jsontext.Value(`{"turn":{"durationMs":12000,"usage":{"total":1234}}}`),
		Subsessions:     []channelmodel.SubsessionSummary{{ID: "child-1", Name: "探索代码", ReplyCount: 12, LastReplyTime: at.Add(5 * time.Minute)}},
		SubmessageCount: 43,
	}
	invocation := route.Invocation{Route: route.Route{Scope: route.ScopeLocal, Resource: route.ResourceMessage, IDs: []string{"s1", "m1"}}}
	var output bytes.Buffer
	if err := renderMessage(&output, invocation, item, true); err != nil {
		t.Fatal(err)
	}
	want := "model-x(m1)  2026-03-04 18:45:22  succeeded\n" +
		"Processed 12s · 1.2k tokens\n" +
		"line one\nline two\n" +
		"↳ subsession child-1  探索代码  replies: 12  2026-03-04 18:50:22\n" +
		"View: morning session s1 subsession child-1\n" +
		"Submessages (43): morning session s1 message m1 submessage\n"
	if output.String() != want {
		t.Fatalf("message =\n%s\nwant\n%s", output.String(), want)
	}
	if strings.Contains(output.String(), `\x0a`) {
		t.Fatal("newline was escaped")
	}
}

func TestRenderMessageAssistantTurnUsageDetail(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 3, 4, 18, 45, 22, 0, time.Local)
	item := channelmodel.Message{
		ID: "m1", SessionID: "s1", SenderID: "assistant", SenderName: "model-x", Time: at, Status: "succeeded",
		Content: "Done",
		Payload: jsontext.Value(`{"turn":{"durationMs":12000,"usage":{"input":10500,"cacheRead":9900,"cacheWrite":500,"output":200,"total":10700}}}`),
	}
	invocation := route.Invocation{Route: route.Route{Scope: route.ScopeLocal, Resource: route.ResourceMessage, IDs: []string{"s1", "m1"}}}

	var listOut bytes.Buffer
	if err := renderMessage(&listOut, invocation, item, false); err != nil {
		t.Fatal(err)
	}
	wantList := "model-x(m1)  18:45:22  succeeded\n" +
		"Processed 12s · 11k tokens\n" +
		"Done\n"
	if listOut.String() != wantList {
		t.Fatalf("list output =\n%s\nwant\n%s", listOut.String(), wantList)
	}

	var detailOut bytes.Buffer
	if err := renderMessage(&detailOut, invocation, item, true); err != nil {
		t.Fatal(err)
	}
	wantDetail := "model-x(m1)  2026-03-04 18:45:22  succeeded\n" +
		"Processed 12s · 11k tokens\n" +
		"Tokens: input 10500 (cache read 9900, cache write 500) · output 200\n" +
		"Done\n"
	if detailOut.String() != wantDetail {
		t.Fatalf("detail output =\n%s\nwant\n%s", detailOut.String(), wantDetail)
	}
}

func TestRenderMessageChannelSenderAndQuote(t *testing.T) {
	t.Parallel()
	item := channelmodel.Message{
		ID: "msg-9", SessionID: "room/main", SenderID: "contact_abc", SenderName: "张三", IsSelf: false,
		Time: time.Date(2026, 3, 4, 9, 0, 0, 0, time.Local), Type: "text", Content: "好的",
		Payload: jsontext.Value(`{"quote":{"senderName":"李四","content":"明天开会"}}`),
	}
	invocation := route.Invocation{Route: route.Route{Scope: route.ScopeChannel, ChannelID: "c1", Resource: route.ResourceMessage, List: true, IDs: []string{"room/main"}}}
	var output bytes.Buffer
	if err := renderMessage(&output, invocation, item, false); err != nil {
		t.Fatal(err)
	}
	text := output.String()
	if !strings.HasPrefix(text, "张三<contact_abc>(msg-9)  09:00:00\n") {
		t.Fatalf("header = %q", text)
	}
	for _, part := range []string{"> [Quote|李四]", "> 明天开会", "好的"} {
		if !strings.Contains(text, part) {
			t.Fatalf("output %q missing %q", text, part)
		}
	}
	if strings.Contains(text, "Process") {
		t.Fatalf("plain IM message has a turn summary: %q", text)
	}
}

func TestSubmessageHintUsesChannelPrefixAndQuotes(t *testing.T) {
	t.Parallel()
	item := channelmodel.Message{ID: "-m1", SessionID: "s1", SubmessageCount: 2}
	invocation := route.Invocation{Route: route.Route{Scope: route.ScopeChannel, ChannelID: "c1", Resource: route.ResourceMessage, List: true, IDs: []string{"s1"}}}
	var output bytes.Buffer
	if err := renderMessage(&output, invocation, item, false); err != nil {
		t.Fatal(err)
	}
	want := "Submessages (2): morning channel -- 'c1' session 's1' message '-m1' submessage"
	if !strings.Contains(output.String(), want) {
		t.Fatalf("output %q missing %q", output.String(), want)
	}
	parsed := parseNextPageCommand(t, strings.TrimPrefix(want, "Submessages (2): "))
	if parsed.Route.Resource != route.ResourceSubmessage || parsed.Route.ChannelID != "c1" ||
		len(parsed.Route.IDs) != 2 || parsed.Route.IDs[1] != "-m1" {
		t.Fatalf("hint parses to %+v", parsed.Route)
	}
}

func TestRenderMessagesGroupsByDay(t *testing.T) {
	t.Parallel()
	day1 := time.Date(2026, 3, 4, 23, 59, 0, 0, time.Local)
	items := []channelmodel.Message{
		{ID: "a", SenderName: "u", Time: day1, Content: "x"},
		{ID: "b", SenderName: "u", Time: day1.Add(30 * time.Second), Content: "y"},
		{ID: "c", SenderName: "u", Time: day1.Add(2 * time.Minute), Content: "z"},
	}
	var output bytes.Buffer
	if err := renderMessages(&output, route.Invocation{}, items); err != nil {
		t.Fatal(err)
	}
	text := output.String()
	if strings.Count(text, "2026-03-04\n") != 1 || strings.Count(text, "2026-03-05\n") != 1 {
		t.Fatalf("date lines = %q", text)
	}
	if !strings.Contains(text, "u(c)  00:01:00") {
		t.Fatalf("clock time missing: %q", text)
	}
}

func TestRenderToolSubmessage(t *testing.T) {
	t.Parallel()
	var long strings.Builder
	for i := range 30 {
		long.WriteString("out line ")
		long.WriteString(string(rune('a' + i%26)))
		long.WriteString("\n")
	}
	item := channelmodel.Submessage{
		ID: "b4", Position: 4, Type: "tool", Status: "succeeded",
		Time: time.Date(2026, 3, 4, 18, 45, 31, 0, time.Local),
		Data: jsontext.Value(`{"name":"Bash","kind":"command","arguments":{"command":"go test ./...","description":"run"},"output":` +
			jsonString(long.String()) + `}`),
	}
	var output bytes.Buffer
	if err := renderSubmessages(&output, []channelmodel.Submessage{item}); err != nil {
		t.Fatal(err)
	}
	text := output.String()
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if lines[1] != "#4  18:45:31  command  Bash  succeeded" || lines[2] != "$ go test ./..." {
		t.Fatalf("tool header = %q", text)
	}
	if lines[len(lines)-1] != ellipsis || strings.Count(text, "out line") != toolOutputLines {
		t.Fatalf("tool output not clipped to %d lines: %q", toolOutputLines, text)
	}
	if strings.Contains(text, `"arguments"`) || strings.Contains(text, "{") {
		t.Fatalf("raw data JSON leaked: %q", text)
	}
}

func TestToolSummaryFallbacks(t *testing.T) {
	t.Parallel()
	read := decodeToolStep(jsontext.Value(`{"name":"Read","kind":"read","arguments":{"file_path":"/tmp/a.go"}}`))
	if got := toolSummary("read", read); got != "/tmp/a.go" {
		t.Fatalf("read summary = %q", got)
	}
	search := decodeToolStep(jsontext.Value(`{"name":"Grep","kind":"search","arguments":{"pattern":"TODO","path":"src"}}`))
	if got := toolSummary("search", search); got != "TODO  src" {
		t.Fatalf("search summary = %q", got)
	}
	titled := decodeToolStep(jsontext.Value(`{"name":"mcp","kind":"other","title":"Lookup","arguments":{"x":1}}`))
	if got := toolSummary("other", titled); got != "Lookup" {
		t.Fatalf("title fallback = %q", got)
	}
	var output bytes.Buffer
	failed := channelmodel.Submessage{Position: 1, Type: "tool", Status: "failed",
		Data: jsontext.Value(`{"name":"x","arguments":{"a":1},"error":"boom"}`)}
	if err := renderSubmessage(&output, failed); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Error: boom") || !strings.Contains(output.String(), "  \"a\": 1") {
		t.Fatalf("failed tool = %q", output.String())
	}
}

func TestClipOutputBytes(t *testing.T) {
	t.Parallel()
	text := strings.Repeat("中", toolOutputBytes)
	clipped := clipOutput(text)
	if !strings.HasSuffix(clipped, "\n"+ellipsis) || len(clipped) > toolOutputBytes+len("\n"+ellipsis) {
		t.Fatalf("clipped length %d", len(clipped))
	}
	if short := clipOutput("ok\n"); short != "ok" {
		t.Fatalf("short output = %q", short)
	}
}

func TestTruncateWidthCJK(t *testing.T) {
	t.Parallel()
	name := strings.Repeat("会话", 30)
	got := truncateWidth(name, nameColumns)
	if displayWidth(got) > nameColumns || !strings.HasSuffix(got, ellipsis) {
		t.Fatalf("truncated %q width %d", got, displayWidth(got))
	}
	if got != strings.Repeat("会话", 9)+ellipsis {
		t.Fatalf("truncated = %q", got)
	}
	if truncateWidth("short", nameColumns) != "short" {
		t.Fatal("short name changed")
	}
}

func TestRenderSessionDetailFields(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 3, 4, 8, 0, 0, 0, time.Local)
	item := channelmodel.Session{
		ID: "room/main", Name: "项目\n群", GroupID: "room/main", LastMessageTime: at,
		Content: "第一行\n第二行", Payload: jsontext.Value(`{"unreadCount":3,"nativeSessionID":"room/main"}`),
	}
	var output bytes.Buffer
	if err := renderSessionDetail(&output, item); err != nil {
		t.Fatal(err)
	}
	want := "项目 群(room/main)\n" +
		"group:          room/main\n" +
		"last:           2026-03-04 08:00:00\n" +
		"unread:         3\n" +
		"content:        第一行\n" +
		"                第二行\n"
	if output.String() != want {
		t.Fatalf("detail =\n%q\nwant\n%q", output.String(), want)
	}
}

func TestRenderSubsessionDetail(t *testing.T) {
	t.Parallel()
	invocation := route.Invocation{Route: route.Route{Scope: route.ScopeLocal, Resource: route.ResourceSubsession, IDs: []string{"s1", "child-1"}}}
	item := channelmodel.Subsession{ID: "child-1", SessionID: "s1", AnchorMessageID: "m1", Name: "探索", ReplyCount: 2,
		LastReplyTime: time.Date(2026, 3, 4, 8, 0, 0, 0, time.Local), Content: "a\nb"}
	var output bytes.Buffer
	if err := renderSubsession(&output, invocation, item); err != nil {
		t.Fatal(err)
	}
	want := "探索(child-1)  2026-03-04 08:00:00\n" +
		"session:        s1\n" +
		"anchor:         m1\n" +
		"replies:        2\n" +
		"\n" +
		"a\nb\n" +
		"\n" +
		"View messages: morning session s1 message --subsession child-1\n"
	if output.String() != want {
		t.Fatalf("subsession =\n%q\nwant\n%q", output.String(), want)
	}
}

func TestSenderLabel(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, sender, id, want string
	}{
		{name: "agent assistant", sender: "claude-opus-5.5", id: "assistant", want: "claude-opus-5.5"},
		{name: "agent user", sender: "me", id: "user", want: "me"},
		{name: "example", sender: "张三", id: "contact_abc", want: "张三<contact_abc>"},
		{name: "same as name", sender: "contact_abc", id: "contact_abc", want: "contact_abc"},
		{name: "empty id", sender: "张三", id: "", want: "张三"},
		{name: "role id without name", sender: "", id: "assistant", want: "assistant"},
		{name: "nothing", sender: "", id: "", want: "-"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := senderLabel(tt.sender, tt.id, true); got != tt.want {
				t.Fatalf("senderLabel(%q, %q) = %q, want %q", tt.sender, tt.id, got, tt.want)
			}
		})
	}
}

func TestListFooterTotal(t *testing.T) {
	t.Parallel()
	invocation := route.Invocation{Route: route.Route{Scope: route.ScopeLocal, Resource: route.ResourceSession, List: true}, Query: route.Query{Limit: 1}}
	data := jsontext.Value(`{"items":[{"id":"s1","name":"n"}],"pagination":{"has_more_before":true,"has_more_after":false,"before_cursor":"B"},"total":7}`)
	var output bytes.Buffer
	if err := renderRoute(&output, invocation, ipc.Envelope{Code: ipc.CodeOK, Data: data}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "\nTotal: 7\n\nNext page: morning session --limit 1 --before 'B'") {
		t.Fatalf("footer = %q", output.String())
	}
}

func TestChannelBlocksHaveNoTrailingSpaces(t *testing.T) {
	t.Parallel()
	var output bytes.Buffer
	if err := renderChannels(&output, []platform.Channel{
		{ID: "c1", Type: "example", Name: "Example Channel", AccountID: "acc", Online: true},
		{ID: "c2", Type: "morning-cli", Name: "cli"},
	}); err != nil {
		t.Fatal(err)
	}
	want := "[example]Example Channel(c1)\naccount: acc  online: true\n\n[morning-cli]cli(c2)\nonline: false\n"
	if output.String() != want {
		t.Fatalf("channels = %q, want %q", output.String(), want)
	}
	for line := range strings.SplitSeq(output.String(), "\n") {
		if strings.HasSuffix(line, " ") {
			t.Fatalf("trailing space in %q", line)
		}
	}
}

func TestRenderToolDetailOmitsEmpty(t *testing.T) {
	t.Parallel()
	var output bytes.Buffer
	if err := renderToolDetail(&output, platform.ToolSpec{Name: "session.list", Title: "session.list",
		InputSchema: jsontext.Value(`{"type":"object","properties":{"limit":{"type":"integer"}}}`)}); err != nil {
		t.Fatal(err)
	}
	text := output.String()
	if strings.Contains(text, "title:") || strings.Contains(text, "timeout:") || strings.Contains(text, "output schema") {
		t.Fatalf("empty values printed: %q", text)
	}
	if !strings.Contains(text, "input schema:   {\n") || !strings.Contains(text, "                  \"type\": \"object\",") {
		t.Fatalf("schema not indented: %q", text)
	}
}

func TestRenderGroupDetailMemberHint(t *testing.T) {
	t.Parallel()
	invocation := route.Invocation{Route: route.Route{Scope: route.ScopeChannel, ChannelID: "c1", Resource: route.ResourceGroup, IDs: []string{"g1"}}}
	var output bytes.Buffer
	if err := renderGroupDetail(&output, invocation, platform.Group{ID: "g1", Name: "Team", Payload: jsontext.Value(`{"memberCount":12}`)}); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"Team(g1)\n", "members:        12\n", "View members: morning channel c1 group g1 member"} {
		if !strings.Contains(output.String(), part) {
			t.Fatalf("group %q missing %q", output.String(), part)
		}
	}
}

func TestRouteFailureHumanText(t *testing.T) {
	t.Parallel()
	session := route.Invocation{Route: route.Route{Scope: route.ScopeLocal, Resource: route.ResourceSession, IDs: []string{"nope"}}}
	err := routeFailure(session, &ipc.Envelope{Code: http.StatusNotFound, Message: "The requested record was not found"}, nil)
	text := describeText(err)
	if !strings.Contains(text, "not found") || !strings.Contains(text, "Hint: List sessions to verify the ID: morning session") || strings.Contains(text, "Retry") {
		t.Fatalf("session 404 text = %q", text)
	}
	tool := route.Invocation{Route: route.Route{Scope: route.ScopeChannel, ChannelID: "c1", Resource: route.ResourceContact, List: true}}
	err = routeFailure(tool, &ipc.Envelope{Code: http.StatusNotFound, Message: "morning resource not found: Tool not found"}, nil)
	text = describeText(err)
	if !strings.Contains(text, "does not support") || strings.Contains(text, "Hint:") {
		t.Fatalf("tool missing text = %q", text)
	}
	other := &ipc.Envelope{Code: http.StatusServiceUnavailable, Message: "down"}
	sentinel := routeFailure(tool, other, errRouteNotFound)
	if sentinel != errRouteNotFound {
		t.Fatalf("other failures must pass through, got %v", sentinel)
	}
}

// TestNextPageCommandEscapesControlCharsInCursor ensures a cursor containing a
// terminal escape sequence (e.g. ESC[2J) is not printed raw to the output.
func TestNextPageCommandEscapesControlCharsInCursor(t *testing.T) {
	t.Parallel()
	inv := route.Invocation{
		Route: route.Route{Scope: route.ScopeLocal, Resource: route.ResourceMessage, List: true, IDs: []string{"s1"}},
		Query: route.Query{Limit: 10},
	}
	cursor := "abc\x1b[2Jdef"
	var output bytes.Buffer
	pagination := channelmodel.Pagination{HasMoreBefore: true, BeforeCursor: cursor}
	if err := renderNextPages(&output, inv, pagination); err != nil {
		t.Fatal(err)
	}
	text := output.String()
	if strings.ContainsRune(text, '\x1b') {
		t.Fatalf("output contains raw ESC from cursor: %q", text)
	}
	if !strings.Contains(text, `\x1b`) {
		t.Fatalf("output missing escaped ESC marker: %q", text)
	}
}

// TestSubsessionLineCopyableCommand checks that each subsession summary line is
// followed by a copyable command and that the command round-trips back to the
// correct ResourceSubsession route with the right IDs.
func TestSubsessionLineCopyableCommand(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 3, 4, 18, 45, 22, 0, time.Local)
	item := channelmodel.Message{
		ID: "m1", SessionID: "s1",
		Subsessions: []channelmodel.SubsessionSummary{{ID: "child-2", Name: "探索", ReplyCount: 3, LastReplyTime: at}},
	}
	invocation := route.Invocation{Route: route.Route{Scope: route.ScopeLocal, Resource: route.ResourceMessage, IDs: []string{"s1", "m1"}}}
	var output bytes.Buffer
	if err := renderMessage(&output, invocation, item, false); err != nil {
		t.Fatal(err)
	}
	text := output.String()
	prefix := "View: "
	idx := strings.Index(text, prefix)
	if idx == -1 {
		t.Fatalf("output missing View: line: %q", text)
	}
	commandLine, _, _ := strings.Cut(text[idx+len(prefix):], "\n")
	parsed := parseNextPageCommand(t, commandLine)
	if parsed.Route.Resource != route.ResourceSubsession {
		t.Fatalf("subsession command resource = %q, want ResourceSubsession (command %q)", parsed.Route.Resource, commandLine)
	}
	if len(parsed.Route.IDs) < 2 || parsed.Route.IDs[0] != "s1" || parsed.Route.IDs[1] != "child-2" {
		t.Fatalf("subsession command IDs = %v, want [s1 child-2] (command %q)", parsed.Route.IDs, commandLine)
	}
}

func jsonString(value string) string {
	raw, _ := jsontext.AppendQuote(nil, value)
	return string(raw)
}

func TestStatusSkippedRecords(t *testing.T) {
	t.Parallel()
	for _, count := range []*int{nil, new(0), new(3)} {
		status := ipc.Status{Diagnostics: ipc.Diagnostics{SkippedRecords: count}}
		var out bytes.Buffer
		if err := RenderStatus(&out, &status, true); err != nil {
			t.Fatal(err)
		}
		var decoded struct {
			Data ipc.Status `json:"data"`
		}
		if err := json.Unmarshal(out.Bytes(), &decoded); err != nil {
			t.Fatal(err)
		}
		if count == nil {
			if decoded.Data.Diagnostics.SkippedRecords != nil {
				t.Fatal("unknown JSON count is present")
			}
		} else if decoded.Data.Diagnostics.SkippedRecords == nil || *decoded.Data.Diagnostics.SkippedRecords != *count {
			t.Fatalf("JSON skip count: %s", &out)
		}
		out.Reset()
		if err := RenderStatus(&out, &status, false); err != nil {
			t.Fatal(err)
		}
		if count == nil {
			if strings.Contains(out.String(), "skippedRecords") {
				t.Fatalf("unknown count rendered: %s", &out)
			}
		} else if !strings.Contains(out.String(), fmt.Sprintf("skippedRecords=%d", *count)) {
			t.Fatalf("missing skip count: %s", &out)
		}
	}
}
