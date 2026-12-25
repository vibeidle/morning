package query_test

import (
	"context"
	"database/sql"
	json "encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	_ "modernc.org/sqlite"

	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/provider/claude"
	"github.com/vibeidle/morning/internal/morningcli/query"
	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/store"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
)

func writeJSONL(t *testing.T, path string, lines []map[string]any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, l := range lines {
		raw, err := json.Marshal(l)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(raw)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestQueryEndToEndCrossSearchSubmessagePagingAndSingleSessionRefresh(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	home := t.TempDir()
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)

	s1Path := filepath.Join(root, "projects", "-repo-a", "sess-a.jsonl")
	s2Path := filepath.Join(root, "projects", "-repo-b", "sess-b.jsonl")

	writeJSONL(t, s1Path, []map[string]any{
		{
			"type": "user", "uuid": "u1", "sessionId": "sess-a", "cwd": "/repo/a",
			"timestamp": t0.Format(time.RFC3339),
			"message":   map[string]any{"role": "user", "content": "Find NEEDLE_X in repo A"},
		},
		{
			"type": "assistant", "uuid": "a1", "sessionId": "sess-a",
			"timestamp": t0.Add(2 * time.Second).Format(time.RFC3339),
			"message": map[string]any{
				"role": "assistant", "model": "claude-sonnet-4-6",
				"content": []any{
					map[string]any{"type": "thinking", "thinking": "Checking repo A"},
					map[string]any{"type": "text", "text": "Found NEEDLE_X here"},
					map[string]any{"type": "tool_use", "id": "call-1", "name": "Read", "input": map[string]any{"path": "a.go"}},
				},
				"stop_reason": "tool_use",
				"usage":       map[string]any{"input_tokens": 100, "cache_read_input_tokens": 900, "output_tokens": 50},
			},
		},
		{
			"type": "user", "uuid": "u2", "sessionId": "sess-a",
			"timestamp": t0.Add(3 * time.Second).Format(time.RFC3339),
			"message": map[string]any{
				"role":    "user",
				"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "call-1", "content": "file content"}},
			},
		},
		{
			"type": "assistant", "uuid": "a2", "sessionId": "sess-a",
			"timestamp": t0.Add(4 * time.Second).Format(time.RFC3339),
			"message": map[string]any{
				"role": "assistant", "model": "claude-sonnet-4-6",
				"content":     []any{map[string]any{"type": "text", "text": "Summary complete."}},
				"stop_reason": "end_turn",
			},
		},
		{
			"type": "user", "uuid": "u-zero", "sessionId": "sess-a",
			"message": map[string]any{"role": "user", "content": "Untimed prompt"},
		},
	})
	writeJSONL(t, s2Path, []map[string]any{
		{
			"type": "user", "uuid": "b-u1", "sessionId": "sess-b", "cwd": "/repo/b",
			"timestamp": t0.Add(time.Minute).Format(time.RFC3339),
			"message":   map[string]any{"role": "user", "content": "Also NEEDLE_X in repo B"},
		},
	})

	st, err := store.Open(ctx, home, "tester@host", zerolog.Nop(), store.Options{Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	p := claude.NewAt(root, st)
	providers := []scan.Provider{p}
	sink := provider.NewSink(st, zerolog.Nop(), nil, nil, nil)
	sched := scan.NewScheduler(st, providers, sink, provider.NewMediaResolver(st), scan.RealClock{}, zerolog.Nop())
	if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("Poll: %v", err)
	}

	var refreshedOwners []string
	reader, err := query.Open(ctx, st, query.SourceReaders(providers), func(ctx context.Context, agent, ownerID string) error {
		refreshedOwners = append(refreshedOwners, ownerID)
		return sched.RefreshSession(ctx, agent, ownerID)
	}, zerolog.Nop())
	if err != nil {
		t.Fatalf("query.Open: %v", err)
	}
	defer reader.Close()

	all, err := reader.ListSessions(ctx, query.SessionOptions{Limit: 10})
	if err != nil || len(all.Items) != 2 || *all.Total != 2 {
		t.Fatalf("ListSessions: len=%d total=%v err=%v", len(all.Items), all.Total, err)
	}
	filtered, err := reader.ListSessions(ctx, query.SessionOptions{Filter: `{"cwd":"/repo/b"}`})
	if err != nil || len(filtered.Items) != 1 || filtered.Items[0].ID != "claude:sess-b" {
		t.Fatalf("ListSessions cwd: %+v err=%v", filtered.Items, err)
	}

	ranged, err := reader.ListMessages(ctx, "claude:sess-a", query.MessageOptions{
		Start: "2026-01-01T09:00:00Z", End: "2026-01-01T11:00:00Z",
	})
	if err != nil {
		t.Fatalf("ListMessages ranged: %v", err)
	}
	for _, m := range ranged.Items {
		if m.ID == "u-zero" {
			t.Fatal("ranged message.list returned zero-time message u-zero")
		}
	}

	singleHits, err := reader.SearchMessages(ctx, "claude:sess-a", query.MessageOptions{Keyword: "NEEDLE_X"})
	if err != nil || len(singleHits.Items) != 2 {
		t.Fatalf("single SearchMessages = %d, err=%v", len(singleHits.Items), err)
	}
	crossHits, err := reader.SearchMessages(ctx, "", query.MessageOptions{Keyword: "NEEDLE_X"})
	if err != nil || len(crossHits.Items) != 3 {
		t.Fatalf("cross-session SearchMessages = %d, want 3, err=%v", len(crossHits.Items), err)
	}

	subPage1, err := reader.ListSubmessages(ctx, "claude:sess-a", "a1", query.PageOptions{Limit: 2})
	if err != nil || len(subPage1.Items) != 2 || *subPage1.Total != 4 || !subPage1.Pagination.HasMoreAfter {
		t.Fatalf("submessage page1: len=%d total=%v more=%v err=%v", len(subPage1.Items), subPage1.Total, subPage1.Pagination.HasMoreAfter, err)
	}
	subPage2, err := reader.ListSubmessages(ctx, "claude:sess-a", "a1", query.PageOptions{Limit: 2, After: subPage1.Pagination.AfterCursor})
	if err != nil || len(subPage2.Items) != 2 || subPage2.Pagination.HasMoreAfter {
		t.Fatalf("submessage page2: len=%d more=%v err=%v", len(subPage2.Items), subPage2.Pagination.HasMoreAfter, err)
	}
	subBack, err := reader.ListSubmessages(ctx, "claude:sess-a", "a1", query.PageOptions{Limit: 2, Before: subPage2.Pagination.BeforeCursor})
	if err != nil || len(subBack.Items) != 2 || subBack.Items[0].ID != subPage1.Items[0].ID {
		t.Fatalf("submessage reverse page mismatch: %+v err=%v", subBack.Items, err)
	}

	est, err := reader.EstimateMessages(ctx, channelmodel.MessageEstimateQuery{
		SessionID: "claude:sess-a", G: "hour", Start: "2026-01-01T09:00:00Z", End: "2026-01-01T12:00:00Z",
	})
	if err != nil || est.Total.Messages != 2 || est.Total.TextBytes == 0 {
		t.Fatalf("EstimateMessages: %+v err=%v", est, err)
	}

	writeJSONL(t, s2Path, []map[string]any{
		{
			"type": "user", "uuid": "b-u1", "sessionId": "sess-b", "cwd": "/repo/b",
			"timestamp": t0.Add(time.Minute).Format(time.RFC3339),
			"message":   map[string]any{"role": "user", "content": "REWRITTEN_BODY_V2"},
		},
	})
	msgB, err := reader.GetMessage(ctx, "claude:sess-b", "b-u1")
	if err != nil {
		t.Fatalf("GetMessage after rewrite: %v", err)
	}
	if msgB.Content != "REWRITTEN_BODY_V2" {
		t.Fatalf("msgB.Content = %q, want REWRITTEN_BODY_V2", msgB.Content)
	}
	if len(refreshedOwners) != 1 || refreshedOwners[0] != "claude:sess-b" {
		t.Fatalf("single-session refresh owners = %v, want [claude:sess-b]", refreshedOwners)
	}

	if err := os.Remove(s2Path); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.GetSession(ctx, "claude:sess-b"); !errors.Is(err, query.ErrNotFound) {
		t.Fatalf("GetSession after delete = %v, want ErrNotFound", err)
	}
}

// TestM8SameLengthSameMtimeInPlaceRefresh reproduces M8-3:
// rewriting "hello" -> "world" (identical length!) and restoring mtime triggers ErrSourceChanged on GetMessage;
// RefreshSession MUST bypass the unchanged fast-path, re-parse, and return "world".
func TestM8SameLengthSameMtimeInPlaceRefresh(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	home := t.TempDir()
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)

	path := filepath.Join(root, "projects", "-same", "s1.jsonl")
	writeJSONL(t, path, []map[string]any{{
		"type": "user", "uuid": "u1", "sessionId": "s1", "cwd": "/repo",
		"timestamp": t0.Format(time.RFC3339),
		"message":   map[string]any{"role": "user", "content": "hello"},
	}})
	origInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(ctx, home, "tester@host", zerolog.Nop(), store.Options{Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	p := claude.NewAt(root, st)
	providers := []scan.Provider{p}
	sched := scan.NewScheduler(st, providers, provider.NewSink(st, zerolog.Nop(), nil, nil, nil), provider.NewMediaResolver(st), scan.RealClock{}, zerolog.Nop())
	if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	reader, err := query.Open(ctx, st, query.SourceReaders(providers), sched.RefreshSession, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	replaced := strings.Replace(string(raw), `"hello"`, `"world"`, 1)
	if len(replaced) != len(raw) {
		t.Fatalf("expected same length")
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte(replaced), 0); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if err := os.Chtimes(path, origInfo.ModTime(), origInfo.ModTime()); err != nil {
		t.Fatal(err)
	}

	msg, err := reader.GetMessage(ctx, "claude:s1", "u1")
	if err != nil {
		t.Fatalf("GetMessage after same-length/same-mtime rewrite failed: %v", err)
	}
	if msg.Content != "world" {
		t.Fatalf("msg.Content = %q, want world", msg.Content)
	}
}

// TestM9DirRenameEACCESPreservesIndex reproduces M9:
// renaming an indexed project dir and chmod 000 must NOT cause session.get to delete the owner index.
func TestM9DirRenameEACCESPreservesIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	home := t.TempDir()
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)

	origDir := filepath.Join(root, "projects", "-orig")
	movedDir := filepath.Join(root, "projects", "-moved")
	writeJSONL(t, filepath.Join(origDir, "s1.jsonl"), []map[string]any{{
		"type": "user", "uuid": "u1", "sessionId": "s1", "cwd": "/repo",
		"timestamp": t0.Format(time.RFC3339),
		"message":   map[string]any{"role": "user", "content": "keep me"},
	}})

	st, err := store.Open(ctx, home, "tester@host", zerolog.Nop(), store.Options{Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	p := claude.NewAt(root, st)
	providers := []scan.Provider{p}
	sched := scan.NewScheduler(st, providers, provider.NewSink(st, zerolog.Nop(), nil, nil, nil), provider.NewMediaResolver(st), scan.RealClock{}, zerolog.Nop())
	if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	reader, err := query.Open(ctx, st, query.SourceReaders(providers), sched.RefreshSession, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()

	if err := os.Rename(origDir, movedDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(movedDir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(movedDir, 0o755) })

	_, err = reader.GetSession(ctx, "claude:s1")
	if err == nil {
		t.Fatal("expected error when renamed project dir is chmod 000")
	}
	if errors.Is(err, query.ErrNotFound) {
		t.Fatalf("M9 regression: GetSession returned ErrNotFound on EACCES after dir rename: %v", err)
	}
	owners, err := st.SessionOwnerIDs(ctx)
	if err != nil || len(owners) != 1 || owners[0] != "claude:s1" {
		t.Fatalf("M9 regression: owner index deleted on EACCES! owners=%v err=%v", owners, err)
	}
}

// TestM10QueryPropagatesUnknownBlobVersion verifies query returns store.ErrUnknownBlobVersion directly
// instead of swallowing it as a generic ErrInternal when decoding a corrupt/future block_refs byte.
func TestM10QueryPropagatesUnknownBlobVersion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	home := t.TempDir()
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)

	writeJSONL(t, filepath.Join(root, "projects", "-blob", "s1.jsonl"), []map[string]any{{
		"type": "user", "uuid": "u1", "sessionId": "s1", "cwd": "/repo",
		"timestamp": t0.Format(time.RFC3339),
		"message":   map[string]any{"role": "user", "content": "hello"},
	}})
	st, err := store.Open(ctx, home, "tester@host", zerolog.Nop(), store.Options{Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	p := claude.NewAt(root, st)
	providers := []scan.Provider{p}
	sched := scan.NewScheduler(st, providers, provider.NewSink(st, zerolog.Nop(), nil, nil, nil), provider.NewMediaResolver(st), scan.RealClock{}, zerolog.Nop())
	if err := sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatal(err)
	}
	reader, err := query.Open(ctx, st, query.SourceReaders(providers), sched.RefreshSession, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()

	rawDB, err := sql.Open("sqlite", store.SessionsPath(home))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawDB.ExecContext(ctx, `UPDATE messages SET block_refs = x'ff'`); err != nil {
		t.Fatal(err)
	}
	_ = rawDB.Close()

	if _, err := reader.GetMessage(ctx, "claude:s1", "u1"); !errors.Is(err, store.ErrUnknownBlobVersion) {
		t.Fatalf("GetMessage err = %v, want store.ErrUnknownBlobVersion", err)
	}
	if _, err := reader.ListSubmessages(ctx, "claude:s1", "u1", query.PageOptions{}); !errors.Is(err, store.ErrUnknownBlobVersion) {
		t.Fatalf("ListSubmessages err = %v, want store.ErrUnknownBlobVersion", err)
	}
}
