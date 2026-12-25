package cli

import (
	"context"
	json "encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/morningcli/daemon"
	"github.com/vibeidle/morning/internal/morningcli/ipc"
	"github.com/vibeidle/morning/internal/morningcli/route"
	"github.com/vibeidle/morning/pkg/channel"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
)

// TestLocalReadCommandsEndToEnd runs serially because it sets CLAUDE_CONFIG_DIR.
func TestLocalReadCommandsEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database")
	}
	home := testHome(t)
	claudeDir := filepath.Join(os.Getenv("MORNING_HOME"), "sources", "claude")
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	writeClaudeFixture(t, claudeDir)
	writeEnvFile(t, home, "http://127.0.0.1:18080", 0o600)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stdout, stderr syncBuffer
	exited := make(chan int, 1)
	go func() {
		exited <- Execute(ctx, []string{"start", "--agent", "claude", "--foreground"}, &stdout, &stderr)
	}()
	waitIndexReady(t, home)
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			_, _ = daemon.Stop(context.Background(), home)
			cancel()
		}
	})

	sessions := listSessions(t)
	if len(sessions.Items) != 1 || sessions.Items[0].ID != "claude:sess-e2e" {
		t.Fatalf("sessions = %+v, want sess-e2e", sessions.Items)
	}
	if !strings.Contains(string(sessions.Items[0].Payload), `"agent":"claude"`) {
		t.Fatalf("session payload = %s, want agent claude", sessions.Items[0].Payload)
	}

	detail := getSession(t, "claude:sess-e2e")
	if detail.Name != "E2E session" || detail.ID != "claude:sess-e2e" {
		t.Fatalf("session detail = %+v", detail)
	}

	main := listMessages(t, "session", "claude:sess-e2e", "message", "--json")
	if len(main.Items) != 2 || main.Items[0].ID != "u1" || main.Items[1].IsSelf {
		t.Fatalf("main timeline = %+v, want one input and one assistant turn", main.Items)
	}
	assistantID := main.Items[1].ID

	message := getMessage(t, "claude:sess-e2e", assistantID)
	if message.SubmessageCount < 3 || !strings.Contains(message.Content, "Let me delegate.") {
		t.Fatalf("assistant message = %+v", message)
	}

	blocks := listSubmessages(t, "claude:sess-e2e", assistantID)
	if len(blocks.Items) < 3 {
		t.Fatalf("submessages = %+v, want at least three blocks", blocks.Items)
	}
	if blocks.Items[0].Type != "reasoning" || !hasBlockType(blocks.Items, "tool") {
		t.Fatalf("block types = %+v, want reasoning and tool", blocks.Items)
	}

	child := listMessages(t, "session", "claude:sess-e2e", "message", "--subsession", "child-1", "--json")
	if len(child.Items) != 2 || child.Items[0].ID != "~s.Y2hpbGQtMQ.Y3Ux" || child.Items[1].IsSelf {
		t.Fatalf("child thread = %+v, want one input and one assistant turn", child.Items)
	}
	for _, item := range child.Items {
		if item.ID == "gu1" || strings.HasPrefix(item.ID, "gu1.") {
			t.Fatalf("child thread leaked grandchild message: %+v", child.Items)
		}
	}

	subsession := getSubsession(t, "claude:sess-e2e", "child-1")
	if subsession.SessionID != "claude:sess-e2e" || subsession.AnchorMessageID != assistantID || subsession.ID != "child-1" {
		t.Fatalf("subsession = %+v, want anchor %s", subsession, assistantID)
	}

	code, out, errText := execute(t, "session", "claude:sess-e2e", "subsession", "orphan-1", "--json")
	if code != 1 {
		t.Fatalf("orphan subsession code = %d stderr %q", code, errText)
	}
	failure := decodeSingleContainer(t, out)
	if failure.Code == "" || failure.Code == "ok" || !strings.Contains(strings.ToLower(failure.Message), "not found") {
		t.Fatalf("orphan envelope = %+v, want not-found failure", failure)
	}

	first := listMessages(t, "session", "claude:sess-e2e", "message", "--limit", "1", "--json")
	if len(first.Items) != 1 || !first.Pagination.HasMoreBefore || first.Pagination.BeforeCursor == "" {
		t.Fatalf("first page = %+v", first)
	}
	previous := listMessages(t, "session", "claude:sess-e2e", "message", "--limit", "1", "--before", first.Pagination.BeforeCursor, "--json")
	if len(previous.Items) != 1 || previous.Items[0].ID == first.Items[0].ID {
		t.Fatalf("previous page = %+v, want an earlier distinct message", previous.Items)
	}

	code, human, errText := execute(t, "session", "claude:sess-e2e", "message", "--limit", "1")
	if code != 0 {
		t.Fatalf("human message list code = %d stderr %q", code, errText)
	}
	if !strings.Contains(human, "Next page: morning session --limit 1 --before ") {
		t.Fatalf("human output is missing a copyable next-page command: %q", human)
	}
	if !strings.Contains(human, "succeeded") {
		t.Fatalf("human output is missing the message status: %q", human)
	}
	code, human, _ = execute(t, "session", "claude:sess-e2e", "message", "--type", "text", "--limit", "20", "--keyword", "Finished")
	if code != 0 || !strings.Contains(human, `\x1b[31m`) || strings.Contains(human, "\x1b") {
		t.Fatalf("human escape output = code %d %q", code, human)
	}

	code, out, errText = execute(t, "stop", "--agent", "claude")
	if code != 0 {
		t.Fatalf("stop code = %d stderr %q (stdout %q)", code, errText, out)
	}
	stopped = true
	select {
	case exitCode := <-exited:
		if exitCode != 0 {
			t.Fatalf("foreground start exit = %d stderr %q", exitCode, stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("foreground daemon did not exit after stop")
	}
}

func waitIndexReady(t *testing.T, home string) *ipc.Status {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		status, err := daemon.Status(context.Background(), home)
		if err == nil {
			switch status.Index.State {
			case ipc.IndexReady:
				return status
			case ipc.IndexFailed:
				t.Fatalf("index failed: %+v", status.Index)
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("index did not become ready")
	return nil
}

func listSessions(t *testing.T) channel.PageResult[channelmodel.Session] {
	t.Helper()
	return decodePage[channelmodel.Session](t, "session", "--json")
}

func getSession(t *testing.T, sessionID string) channelmodel.Session {
	t.Helper()
	return decodeDetail[channelmodel.Session](t, "session", sessionID, "--json")
}

func listMessages(t *testing.T, args ...string) channel.PageResult[channelmodel.Message] {
	t.Helper()
	return decodePage[channelmodel.Message](t, args...)
}

func getMessage(t *testing.T, sessionID, messageID string) channelmodel.Message {
	t.Helper()
	return decodeDetail[channelmodel.Message](t, "session", sessionID, "message", messageID, "--json")
}

func listSubmessages(t *testing.T, sessionID, messageID string) channel.PageResult[channelmodel.Submessage] {
	t.Helper()
	return decodePage[channelmodel.Submessage](t, "session", sessionID, "message", messageID, "submessage", "--json")
}

func getSubsession(t *testing.T, sessionID, subsessionID string) channelmodel.Subsession {
	t.Helper()
	return decodeDetail[channelmodel.Subsession](t, "session", sessionID, "subsession", subsessionID, "--json")
}

func decodePage[T any](t *testing.T, args ...string) channel.PageResult[T] {
	t.Helper()
	code, stdout, stderr := execute(t, args...)
	if code != 0 {
		t.Fatalf("%v = code %d stderr %q", args, code, stderr)
	}
	envelope := decodeSingleContainer(t, stdout)
	var page channel.PageResult[T]
	if err := json.Unmarshal(envelope.Data, &page); err != nil {
		t.Fatalf("%v data = %v", args, err)
	}
	return page
}

func decodeDetail[T any](t *testing.T, args ...string) T {
	t.Helper()
	code, stdout, stderr := execute(t, args...)
	if code != 0 {
		t.Fatalf("%v = code %d stderr %q", args, code, stderr)
	}
	envelope := decodeSingleContainer(t, stdout)
	var value T
	if err := json.Unmarshal(envelope.Data, &value); err != nil {
		t.Fatalf("%v data = %v", args, err)
	}
	return value
}

func hasBlockType(items []channelmodel.Submessage, kind string) bool {
	for _, item := range items {
		if item.Type == kind {
			return true
		}
	}
	return false
}

// writeClaudeFixture creates sanitized history in the provider's native format without reading the real home directory.
func writeClaudeFixture(t *testing.T, configDir string) {
	t.Helper()
	project := filepath.Join(configDir, "projects", "-tmp-demo")
	agentDir := filepath.Join(project, "sess-e2e", "subagents")
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	writeFixtureFile(t, filepath.Join(project, "sess-e2e.jsonl"), strings.Join([]string{
		`{"type":"user","uuid":"u1","parentUuid":null,"sessionId":"sess-e2e","cwd":"/tmp/demo","timestamp":"2026-01-01T00:00:00Z","isSidechain":false,"version":"2.1.0","message":{"role":"user","content":"Hello there"}}`,
		`{"type":"assistant","uuid":"a1","parentUuid":"u1","sessionId":"sess-e2e","cwd":"/tmp/demo","timestamp":"2026-01-01T00:00:01Z","isSidechain":false,"message":{"role":"assistant","model":"claude-test","content":[{"type":"thinking","thinking":"plan"},{"type":"text","text":"Let me delegate."},{"type":"tool_use","id":"call-1","name":"Agent","input":{"description":"child"}}],"stop_reason":"tool_use","usage":{"input_tokens":10,"output_tokens":5}}}`,
		`{"type":"user","uuid":"u2","parentUuid":"a1","sessionId":"sess-e2e","timestamp":"2026-01-01T00:00:02Z","isSidechain":false,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"call-1","content":"done","is_error":false}]}}`,
		`{"type":"assistant","uuid":"a2","parentUuid":"u2","sessionId":"sess-e2e","cwd":"/tmp/demo","timestamp":"2026-01-01T00:00:03Z","isSidechain":false,"message":{"role":"assistant","model":"claude-test","content":[{"type":"text","text":"Finished.\u001b[31m"}],"stop_reason":"end_turn","usage":{"input_tokens":2,"output_tokens":2}}}`,
		`{"type":"custom-title","customTitle":"E2E session"}`,
	}, "\n")+"\n")
	writeFixtureFile(t, filepath.Join(agentDir, "agent-child.jsonl"), strings.Join([]string{
		`{"type":"user","uuid":"cu1","parentUuid":null,"sessionId":"sess-e2e","agentId":"child-1","isSidechain":true,"cwd":"/tmp/demo","timestamp":"2026-01-01T00:00:10Z","message":{"role":"user","content":"subtask"}}`,
		`{"type":"assistant","uuid":"ca1","parentUuid":"cu1","sessionId":"sess-e2e","agentId":"child-1","isSidechain":true,"timestamp":"2026-01-01T00:00:11Z","message":{"role":"assistant","content":[{"type":"text","text":"child reply"},{"type":"tool_use","id":"call-2","name":"Agent","input":{}}],"stop_reason":"tool_use"}}`,
		`{"type":"assistant","uuid":"ca2","parentUuid":"ca1","sessionId":"sess-e2e","agentId":"child-1","isSidechain":true,"timestamp":"2026-01-01T00:00:12Z","message":{"role":"assistant","content":[{"type":"text","text":"child done"}],"stop_reason":"end_turn"}}`,
	}, "\n")+"\n")
	writeFixtureFile(t, filepath.Join(agentDir, "agent-child.meta.json"), `{"agentType":"general-purpose","description":"Child task","spawnDepth":1,"toolUseId":"call-1","finished":true}`)
	writeFixtureFile(t, filepath.Join(agentDir, "agent-grand.jsonl"), strings.Join([]string{
		`{"type":"user","uuid":"gu1","parentUuid":null,"sessionId":"sess-e2e","agentId":"grand-1","isSidechain":true,"timestamp":"2026-01-01T00:00:20Z","message":{"role":"user","content":"grandchild work"}}`,
		`{"type":"assistant","uuid":"ga1","parentUuid":"gu1","sessionId":"sess-e2e","agentId":"grand-1","isSidechain":true,"timestamp":"2026-01-01T00:00:21Z","message":{"role":"assistant","content":[{"type":"text","text":"grand done"}],"stop_reason":"end_turn"}}`,
	}, "\n")+"\n")
	writeFixtureFile(t, filepath.Join(agentDir, "agent-grand.meta.json"), `{"agentType":"general-purpose","description":"Nested task","spawnDepth":2,"parentAgentId":"child-1","toolUseId":"call-2","finished":true}`)
	writeFixtureFile(t, filepath.Join(agentDir, "agent-orphan.jsonl"), strings.Join([]string{
		`{"type":"user","uuid":"ou1","parentUuid":null,"sessionId":"sess-e2e","agentId":"orphan-1","isSidechain":true,"timestamp":"2026-01-01T00:00:30Z","message":{"role":"user","content":"orphan work"}}`,
		`{"type":"assistant","uuid":"oa1","parentUuid":"ou1","sessionId":"sess-e2e","agentId":"orphan-1","isSidechain":true,"timestamp":"2026-01-01T00:00:31Z","message":{"role":"assistant","content":[{"type":"text","text":"orphan done"}],"stop_reason":"end_turn"}}`,
	}, "\n")+"\n")
	writeFixtureFile(t, filepath.Join(agentDir, "agent-orphan.meta.json"), `{"agentType":"general-purpose","description":"Orphan task","spawnDepth":1,"finished":true}`)
}

func writeFixtureFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile %s: %v", path, err)
	}
}

func TestNextPageCommandKeepsFlagsAndQuotes(t *testing.T) {
	t.Parallel()
	filter := `{"agent":"codex"}`
	limit := 3
	invocation := route.Invocation{
		Route: route.Route{Scope: route.ScopeLocal, Resource: route.ResourceMessage, List: true, IDs: []string{"s 1"}},
		Query: route.Query{Filter: &filter, Limit: limit, Keyword: new("a'b")},
	}
	command := nextPageCommand(invocation, "after", "CURSOR")
	for _, part := range []string{
		"morning session --limit 3",
		`--filter '{"agent":"codex"}'`,
		`--keyword 'a'\''b'`,
		"--after 'CURSOR' -- 's 1' message",
	} {
		if !strings.Contains(command, part) {
			t.Fatalf("command %q missing %q", command, part)
		}
	}
}
