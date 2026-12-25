package agy_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	_ "modernc.org/sqlite"

	"github.com/vibeidle/morning/internal/morningcli/config"
	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/provider/agy"
	"github.com/vibeidle/morning/internal/morningcli/query"
	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/store"
	"github.com/vibeidle/morning/internal/testutil"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
)

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func writeLines(t *testing.T, path string, lines ...any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	for _, l := range lines {
		switch typed := l.(type) {
		case string:
			buf.WriteString(typed)
		default:
			buf.WriteString(mustJSON(t, typed))
		}
		buf.WriteByte('\n')
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func appendLine(t *testing.T, path string, line any) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	raw := ""
	switch typed := line.(type) {
	case string:
		raw = typed
	default:
		raw = mustJSON(t, typed)
	}
	if _, err := f.WriteString(raw + "\n"); err != nil {
		t.Fatal(err)
	}
}

func transcriptPath(root, convID, rel string) string {
	return filepath.Join(root, "brain", convID, ".system_generated", "logs", rel)
}

// --- Protobuf wire encoders for synthetic conversations/<id>.db fixtures ---

func pbVarintField(num int, v uint64) []byte {
	var b []byte
	b = binary.AppendUvarint(b, uint64(num<<3))
	b = binary.AppendUvarint(b, v)
	return b
}

func pbBytesField(num int, data []byte) []byte {
	var b []byte
	b = binary.AppendUvarint(b, uint64(num<<3|2))
	b = binary.AppendUvarint(b, uint64(len(data)))
	return append(b, data...)
}

func pbStringField(num int, s string) []byte { return pbBytesField(num, []byte(s)) }

func pbTimestamp(t time.Time) []byte {
	var b []byte
	b = append(b, pbVarintField(1, uint64(t.Unix()))...)
	if ns := t.Nanosecond(); ns > 0 {
		b = append(b, pbVarintField(2, uint64(ns))...)
	}
	return b
}

func encodeGenMeta(modelField int, model string, lastStepIdx *int) []byte {
	var inner []byte
	if model != "" {
		inner = append(inner, pbStringField(modelField, model)...)
	}
	if lastStepIdx != nil {
		var kv []byte
		kv = append(kv, pbStringField(1, "last_step_index")...)
		kv = append(kv, pbStringField(2, fmt.Sprintf("%d", *lastStepIdx))...)
		inner = append(inner, pbBytesField(20, kv)...)
	}
	return pbBytesField(1, inner)
}

type synthStepMeta struct {
	createdAt  time.Time
	viewableAt time.Time // field 6 (TTFT, intentionally ignored per C9)
	finishedAt time.Time
	input      int64
	output     int64
	cacheWrite int64
	cacheRead  int64
	responseID string
	genIdx     *int64
}

func encodeStepMeta(s synthStepMeta) []byte {
	var b []byte
	if !s.createdAt.IsZero() {
		b = append(b, pbBytesField(1, pbTimestamp(s.createdAt))...)
	}
	if !s.viewableAt.IsZero() {
		b = append(b, pbBytesField(6, pbTimestamp(s.viewableAt))...)
	}
	if !s.finishedAt.IsZero() {
		b = append(b, pbBytesField(7, pbTimestamp(s.finishedAt))...)
	}
	var usage []byte
	if s.input > 0 {
		usage = append(usage, pbVarintField(2, uint64(s.input))...)
	}
	if s.output > 0 {
		usage = append(usage, pbVarintField(3, uint64(s.output))...)
	}
	if s.cacheWrite > 0 {
		usage = append(usage, pbVarintField(4, uint64(s.cacheWrite))...)
	}
	if s.cacheRead > 0 {
		usage = append(usage, pbVarintField(5, uint64(s.cacheRead))...)
	}
	if s.responseID != "" {
		usage = append(usage, pbStringField(11, s.responseID)...)
	}
	if len(usage) > 0 {
		b = append(b, pbBytesField(9, usage)...)
	}
	if s.genIdx != nil {
		b = append(b, pbBytesField(20, pbVarintField(3, uint64(*s.genIdx)))...)
	}
	b = binary.AppendUvarint(b, uint64(99<<3|1))
	b = append(b, 1, 2, 3, 4, 5, 6, 7, 8)
	return b
}

func openSynthDB(t *testing.T, path string, walMode bool) *sql.DB {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	if walMode {
		if _, err := db.Exec("PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0;"); err != nil {
			_ = db.Close()
			t.Fatal(err)
		}
	}
	return db
}

func createConvDBSchema(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS gen_metadata (idx INTEGER PRIMARY KEY, data BLOB);
		CREATE TABLE IF NOT EXISTS steps (idx INTEGER PRIMARY KEY, metadata BLOB);
	`); err != nil {
		t.Fatal(err)
	}
}

func createSummariesDB(t *testing.T, root string, legacySchema bool, rows ...[6]string) {
	t.Helper()
	db := openSynthDB(t, filepath.Join(root, "conversation_summaries.db"), false)
	defer db.Close()
	if legacySchema {
		if _, err := db.Exec(`CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, title TEXT, workspace_uris TEXT, last_modified_time TEXT)`); err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if _, err := db.Exec(`INSERT INTO conversation_summaries (conversation_id, title, workspace_uris, last_modified_time) VALUES (?, ?, ?, ?)`, r[0], r[1], r[3], "2026-12-20 10:00:00+00:00"); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	if _, err := db.Exec(`CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, title TEXT, preview TEXT, workspace_uris TEXT, last_modified_time TEXT, parent_conversation_id TEXT, agent_name TEXT)`); err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if _, err := db.Exec(`INSERT INTO conversation_summaries (conversation_id, title, preview, workspace_uris, last_modified_time, parent_conversation_id, agent_name) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			r[0], r[1], r[2], r[3], "2026-12-20 10:00:00+00:00", r[4], r[5]); err != nil {
			t.Fatal(err)
		}
	}
}

// --- Test Harness ---

type recordedEvent struct {
	kind    store.EventKind
	session string
	msgID   string
}

type recordingPub struct {
	mu     sync.Mutex
	events []recordedEvent
}

func (p *recordingPub) Publish(_ context.Context, _, ownerID string, kind store.EventKind, snapshot []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	var msg channelmodel.Message
	_ = json.Unmarshal(snapshot, &msg)
	p.events = append(p.events, recordedEvent{kind: kind, session: ownerID, msgID: msg.ID})
	return nil
}

func (p *recordingPub) drain() []recordedEvent {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := slices.Clone(p.events)
	p.events = nil
	return out
}

type harness struct {
	home   string
	store  *store.Store
	prov   *agy.Provider
	sched  *scan.Scheduler
	reader *query.Reader
	sink   *provider.Sink
	pub    *recordingPub
}

func newHarness(t *testing.T, roots []string, online func() bool, onlineAt func() time.Time) *harness {
	t.Helper()
	ctx := t.Context()
	home := t.TempDir()
	st, err := store.Open(ctx, home, "tester@host", zerolog.Nop(), store.Options{Agent: "agy"})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	pub := &recordingPub{}
	prov := agy.NewAt(roots, st)
	sink := provider.NewSink(st, zerolog.Nop(), online, onlineAt, pub)
	provs := []scan.Provider{prov}
	sched := scan.NewScheduler(st, provs, sink, provider.NewMediaResolver(st), scan.RealClock{}, zerolog.Nop())
	reader, err := query.Open(ctx, st, query.SourceReaders(provs), sched.RefreshSession, zerolog.Nop())
	if err != nil {
		_ = st.Close()
		t.Fatalf("query.Open: %v", err)
	}
	t.Cleanup(func() {
		_ = reader.Close()
		_ = st.Close()
	})
	return &harness{home: home, store: st, prov: prov, sched: sched, reader: reader, sink: sink, pub: pub}
}

func decodeTurnInfo(t *testing.T, msg channelmodel.Message) struct {
	Turn struct {
		DurationMS int64  `json:"durationMs"`
		Model      string `json:"model"`
		Usage      *struct {
			Input      int64 `json:"input"`
			Output     int64 `json:"output"`
			CacheRead  int64 `json:"cacheRead"`
			CacheWrite int64 `json:"cacheWrite"`
			Total      int64 `json:"total"`
		} `json:"usage"`
	} `json:"turn"`
	InputMissing bool `json:"inputMissing"`
} {
	t.Helper()
	var out struct {
		Turn struct {
			DurationMS int64  `json:"durationMs"`
			Model      string `json:"model"`
			Usage      *struct {
				Input      int64 `json:"input"`
				Output     int64 `json:"output"`
				CacheRead  int64 `json:"cacheRead"`
				CacheWrite int64 `json:"cacheWrite"`
				Total      int64 `json:"total"`
			} `json:"usage"`
		} `json:"turn"`
		InputMissing bool `json:"inputMissing"`
	}
	if err := json.Unmarshal(msg.Payload, &out); err != nil {
		t.Fatalf("unmarshal turn payload %s: %v", string(msg.Payload), err)
	}
	return out
}

// 1. All 4 transcript priority tiers + natural chunk sort (chunk_2 < chunk_10) +
// switching transcript.jsonl -> transcript_full.jsonl keeps deterministic IDs 100% byte-identical (M8).
func TestAgyTranscriptTiersNaturalChunkSortAndDeterministicIDs(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	baseT := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	writeLines(t, transcriptPath(root, "conv-tier4", filepath.Join("chunks", "transcript", "chunk_2.jsonl")),
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\nfirst chunk\n</USER_REQUEST>"},
	)
	writeLines(t, transcriptPath(root, "conv-tier4", filepath.Join("chunks", "transcript", "chunk_10.jsonl")),
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "content": "chunk ten reply"},
	)

	writeLines(t, transcriptPath(root, "conv-tier3", filepath.Join("chunks", "transcript", "chunk_1.jsonl")),
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "lower tier4"},
	)
	writeLines(t, transcriptPath(root, "conv-tier3", "transcript.jsonl"),
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\ntier3 prompt\n</USER_REQUEST>\n<ADDITIONAL_METADATA>ignored</ADDITIONAL_METADATA>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(2 * time.Second).Format(time.RFC3339), "content": "tier3 truncated reply"},
	)

	writeLines(t, transcriptPath(root, "conv-tier2", "transcript.jsonl"),
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "stale tier3"},
	)
	writeLines(t, transcriptPath(root, "conv-tier2", filepath.Join("chunks", "transcript_full", "chunk_2.jsonl")),
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\ntier2 chunk2\n</USER_REQUEST>"},
	)
	writeLines(t, transcriptPath(root, "conv-tier2", filepath.Join("chunks", "transcript_full", "chunk_10.jsonl")),
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "content": "tier2 chunk10"},
	)

	writeLines(t, transcriptPath(root, "conv-tier1", filepath.Join("chunks", "transcript_full", "chunk_1.jsonl")),
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "stale tier2"},
	)
	writeLines(t, transcriptPath(root, "conv-tier1", "transcript_full.jsonl"),
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\ntier1 full\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "content": "tier1 full reply"},
	)

	h := newHarness(t, []string{root}, nil, nil)
	ctx := t.Context()
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("Poll: %v", err)
	}

	assertReply := func(convID, wantUser, wantAssistant string) (string, []string, []string) {
		t.Helper()
		ownerID := "agy:" + provider.NativeKey(convID)
		page, err := h.reader.ListMessages(ctx, ownerID, query.MessageOptions{Limit: 20})
		if err != nil {
			t.Fatalf("ListMessages(%s): %v", convID, err)
		}
		if len(page.Items) != 2 {
			t.Fatalf("%s messages len = %d, want 2", convID, len(page.Items))
		}
		if page.Items[0].Content != wantUser || page.Items[1].Content != wantAssistant {
			t.Fatalf("%s got (%q, %q), want (%q, %q)", convID, page.Items[0].Content, page.Items[1].Content, wantUser, wantAssistant)
		}
		subs, err := h.reader.ListSubmessages(ctx, ownerID, page.Items[1].ID, query.PageOptions{Limit: 20})
		if err != nil {
			t.Fatalf("ListSubmessages(%s): %v", convID, err)
		}
		var subIDs []string
		for _, s := range subs.Items {
			subIDs = append(subIDs, s.ID)
		}
		return ownerID, []string{page.Items[0].ID, page.Items[1].ID}, subIDs
	}

	assertReply("conv-tier4", "first chunk", "chunk ten reply")
	_, beforeMsgIDs, beforeSubIDs := assertReply("conv-tier3", "tier3 prompt", "tier3 truncated reply")
	assertReply("conv-tier2", "tier2 chunk2", "tier2 chunk10")
	assertReply("conv-tier1", "tier1 full", "tier1 full reply")

	wantStep0 := provider.ScopedKey("conv-tier3", "step:0")
	wantStep1 := provider.ScopedKey("conv-tier3", "step:1")
	wantBlock0 := provider.ContentKey(wantStep1, 0)
	if beforeMsgIDs[0] != wantStep0 || beforeMsgIDs[1] != wantStep1 || len(beforeSubIDs) != 1 || beforeSubIDs[0] != wantBlock0 {
		t.Fatalf("IDs = (%v, %v), want ([%s %s], [%s])", beforeMsgIDs, beforeSubIDs, wantStep0, wantStep1, wantBlock0)
	}

	writeLines(t, transcriptPath(root, "conv-tier3", "transcript_full.jsonl"),
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\ntier3 prompt\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "RUNNING", "created_at": baseT.Add(2 * time.Second).Format(time.RFC3339), "content": "draft"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(2 * time.Second).Format(time.RFC3339), "content": "tier3 full upgraded reply"},
	)
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("Poll after upgrade: %v", err)
	}
	_, afterMsgIDs, afterSubIDs := assertReply("conv-tier3", "tier3 prompt", "tier3 full upgraded reply")
	if !slices.Equal(beforeMsgIDs, afterMsgIDs) || !slices.Equal(beforeSubIDs, afterSubIDs) {
		t.Fatalf("IDs drifted across transcript.jsonl -> transcript_full.jsonl switch: before=(%v,%v) after=(%v,%v)", beforeMsgIDs, beforeSubIDs, afterMsgIDs, afterSubIDs)
	}
}

// 2. step_index int & string + idempotent overwrite (emits message.updated, never double-sums tokens!).
func TestAgyStepIndexStringIntAndIdempotentOverwrite(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	now := time.Now().UTC().Truncate(time.Second)
	tPath := transcriptPath(root, "conv-idem", "transcript_full.jsonl")
	writeLines(t, tPath,
		map[string]any{"step_index": "0", "source": "USER", "type": "REQUEST", "created_at": now.Add(-10 * time.Second).Format(time.RFC3339), "content": "<USER_REQUEST>\nouter <USER_REQUEST>inner</USER_REQUEST> tail\n</USER_REQUEST>\n<ADDITIONAL_METADATA>meta</ADDITIONAL_METADATA>"},
		map[string]any{"step_index": "1", "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "RUNNING", "created_at": now.Add(-9 * time.Second).Format(time.RFC3339), "model": "gemini-4-neon-high", "input_tokens": 100, "cache_read_tokens": 200, "output_tokens": 10, "content": "partial"},
	)

	online := true
	onlineAt := now.Add(-5 * time.Second)
	h := newHarness(t, []string{root}, func() bool { return online }, func() time.Time { return onlineAt })
	ctx := t.Context()
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("cold Poll: %v", err)
	}
	if evs := h.pub.drain(); len(evs) != 0 {
		t.Fatalf("cold build emitted %d events, want 0", len(evs))
	}

	appendLine(t, tPath, map[string]any{
		"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE",
		"created_at": now.Format(time.RFC3339), "model": "gemini-4-neon-xhigh",
		"input_tokens": 100, "cache_read_tokens": 200, "output_tokens": 45, "content": "final complete answer",
	})
	if err := h.sched.PollHotFiles(ctx, "agy", []string{tPath}); err != nil {
		t.Fatalf("PollHotFiles: %v", err)
	}
	evs := h.pub.drain()
	if len(evs) != 1 || evs[0].kind != store.EventUpdated {
		t.Fatalf("overwrite events = %+v, want exactly 1 updated event", evs)
	}

	ownerID := "agy:" + provider.NativeKey("conv-idem")
	page, err := h.reader.ListMessages(ctx, ownerID, query.MessageOptions{Limit: 10})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(page.Items) != 2 {
		t.Fatalf("messages = %d, want 2", len(page.Items))
	}
	if page.Items[0].Content != "outer <USER_REQUEST>inner</USER_REQUEST> tail" {
		t.Fatalf("user content = %q", page.Items[0].Content)
	}
	if page.Items[1].Content != "final complete answer" || page.Items[1].Status != "succeeded" {
		t.Fatalf("assistant msg = (%q, %q)", page.Items[1].Content, page.Items[1].Status)
	}
	ti := decodeTurnInfo(t, page.Items[1])
	if ti.Turn.Model != "gemini-4-neon" {
		t.Fatalf("model = %q, want gemini-4-neon", ti.Turn.Model)
	}
	if ti.Turn.Usage == nil || ti.Turn.Usage.Input != 300 || ti.Turn.Usage.CacheRead != 200 || ti.Turn.Usage.Output != 45 || ti.Turn.Usage.Total != 345 {
		t.Fatalf("usage = %+v, want input=300 cacheRead=200 output=45 total=345", ti.Turn.Usage)
	}
}

// 3. Multi-tool_calls in a single PLANNER_RESPONSE paired cleanly with multiple GENERIC tool results.
func TestAgyMultiToolCallsGenericPairingAndReadBodies(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	baseT := time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC)
	tPath := transcriptPath(root, "conv-tools", "transcript_full.jsonl")
	writeLines(t, tPath,
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\nread two files\n</USER_REQUEST>"},
		map[string]any{
			"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE",
			"created_at": baseT.Add(time.Second).Format(time.RFC3339), "model": "gemini-4-neon-medium",
			"thinking": "Let me read both files in parallel.",
			"content":  "Checking a.go and b.go.",
			"tool_calls": []map[string]any{
				{"name": "read_file", "args": map[string]any{"Path": "/repo/a.go"}},
				{"name": "run_command", "args": map[string]any{"CommandLine": "go test ./..."}},
			},
		},
		map[string]any{
			"step_index": 2, "source": "MODEL", "type": "GENERIC", "status": "DONE",
			"created_at": baseT.Add(2 * time.Second).Format(time.RFC3339),
			"content":    "Created At: 2026-12-20T11:00:02Z\nCompleted At: 2026-12-20T11:00:02Z\npackage a\n",
		},
		map[string]any{
			"step_index": 3, "source": "MODEL", "type": "GENERIC", "status": "FAILED",
			"created_at": baseT.Add(3 * time.Second).Format(time.RFC3339),
			"content":    "Created At: 2026-12-20T11:00:03Z\nCompleted At: 2026-12-20T11:00:03Z\nFAIL: exit status 1",
		},
		map[string]any{
			"step_index": 4, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE",
			"created_at": baseT.Add(4 * time.Second).Format(time.RFC3339), "content": "Found a test failure.",
		},
	)

	h := newHarness(t, []string{root}, nil, nil)
	ctx := t.Context()
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("Poll: %v", err)
	}
	ownerID := "agy:" + provider.NativeKey("conv-tools")
	msgs, err := h.reader.ListMessages(ctx, ownerID, query.MessageOptions{Limit: 10})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(msgs.Items) != 2 {
		t.Fatalf("messages len = %d, want 2", len(msgs.Items))
	}
	subs, err := h.reader.ListSubmessages(ctx, ownerID, msgs.Items[1].ID, query.PageOptions{Limit: 20})
	if err != nil {
		t.Fatalf("ListSubmessages: %v", err)
	}
	if len(subs.Items) != 5 {
		t.Fatalf("submessages len = %d, want 5", len(subs.Items))
	}
	if subs.Items[0].Type != "reasoning" || subs.Items[0].Content != "Let me read both files in parallel." {
		t.Fatalf("block 0 = %+v", subs.Items[0])
	}
	if subs.Items[1].Type != "text" || subs.Items[1].Content != "Checking a.go and b.go." {
		t.Fatalf("block 1 = %+v", subs.Items[1])
	}

	var tool0, tool1 struct {
		Name      string         `json:"name"`
		Arguments jsontext.Value `json:"arguments"`
		Output    string         `json:"output"`
		Error     string         `json:"error"`
	}
	if err := json.Unmarshal(subs.Items[2].Data, &tool0); err != nil {
		t.Fatalf("unmarshal tool0: %v", err)
	}
	if err := json.Unmarshal(subs.Items[3].Data, &tool1); err != nil {
		t.Fatalf("unmarshal tool1: %v", err)
	}
	if tool0.Name != "read_file" || tool0.Output != "package a" || tool0.Error != "" || subs.Items[2].Status != "succeeded" {
		t.Fatalf("tool0 = %+v status=%s", tool0, subs.Items[2].Status)
	}
	if tool1.Name != "run_command" || tool1.Output != "FAIL: exit status 1" || tool1.Error == "" || subs.Items[3].Status != "failed" {
		t.Fatalf("tool1 = %+v status=%s", tool1, subs.Items[3].Status)
	}
	if subs.Items[4].Type != "text" || subs.Items[4].Content != "Found a test failure." {
		t.Fatalf("block 4 = %+v", subs.Items[4])
	}
}

// 4. Protobuf .db supplement: served_model suffix stripping, last_step_index = n -> step n+1,
// intra-.db & intra-group response_id dedup, turn.durationMs = lastStep.f7 - firstStep.f1,
// JSONL primary + .db supplement (M9), malformed blob fallback, .db.migrating ignored,
// and M4 zero source-dir writes across active/exited/no-WAL/orphan-WAL.
func TestAgyProtobufSupplementDedupDurationAndM4ZeroWrites(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	baseT := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	createSummariesDB(t, root, false,
		[6]string{"conv-root", "Root Session", "", `["file:///workspaces/demo"]`, "", ""},
		[6]string{"conv-child", "Child Agent", "", `[]`, "conv-root", "researcher"},
		[6]string{"conv-malformed", "Malformed DB", "", `["file:///workspaces/demo"]`, "", ""},
	)

	writeLines(t, transcriptPath(root, "conv-root", "transcript_full.jsonl"),
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\nrun task\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(1 * time.Second).Format(time.RFC3339), "input_tokens": 500, "output_tokens": 20, "cache_read_tokens": 100, "tool_calls": []map[string]any{{"name": "invoke_subagent", "args": map[string]any{"id": "conv-child"}}}},
		map[string]any{"step_index": 2, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(2 * time.Second).Format(time.RFC3339), "input_tokens": 500, "output_tokens": 60, "cache_read_tokens": 100, "content": "working"},
		map[string]any{"step_index": 3, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(4 * time.Second).Format(time.RFC3339), "input_tokens": 999, "output_tokens": 99, "content": "done"},
	)

	writeLines(t, transcriptPath(root, "conv-child", "transcript_full.jsonl"),
		map[string]any{"step_index": 0, "source": "SYSTEM", "type": "SYSTEM_MESSAGE", "created_at": baseT.Add(1500 * time.Millisecond).Format(time.RFC3339), "content": "Subagent dispatch task"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(2 * time.Second).Format(time.RFC3339), "content": "child result"},
	)

	writeLines(t, transcriptPath(root, "conv-malformed", "transcript_full.jsonl"),
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\nfallback\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(2 * time.Second).Format(time.RFC3339), "model": "gemini-4-neon-low", "input_tokens": 10, "output_tokens": 5, "content": "still works"},
	)

	rootDB := openSynthDB(t, filepath.Join(root, "conversations", "conv-root.db"), false)
	createConvDBSchema(t, rootDB)
	lastOne := 1
	gen0, genMissing := int64(0), int64(99)
	if _, err := rootDB.Exec(`INSERT INTO gen_metadata (idx, data) VALUES (0, ?), (1, ?)`,
		encodeGenMeta(19, "gemini-3.8-flash-n", nil),
		encodeGenMeta(21, "gemini-4-argon-d", &lastOne),
	); err != nil {
		t.Fatal(err)
	}
	if _, err := rootDB.Exec(`INSERT INTO steps (idx, metadata) VALUES (1, ?), (2, ?), (3, ?)`,
		encodeStepMeta(synthStepMeta{
			createdAt: baseT.Add(1100 * time.Millisecond), viewableAt: baseT.Add(1300 * time.Millisecond), finishedAt: baseT.Add(1800 * time.Millisecond),
			input: 500, output: 20, cacheRead: 100, responseID: "resp-intra", genIdx: &gen0,
		}),
		encodeStepMeta(synthStepMeta{
			createdAt: baseT.Add(2000 * time.Millisecond), finishedAt: baseT.Add(2900 * time.Millisecond),
			input: 444, output: 44, cacheWrite: 80, cacheRead: 99, responseID: "resp-intra", genIdx: &genMissing,
		}),
		encodeStepMeta(synthStepMeta{
			createdAt: baseT.Add(4000 * time.Millisecond), finishedAt: baseT.Add(5600 * time.Millisecond),
			input: 999, output: 99, responseID: "resp-shared", genIdx: &gen0,
		}),
	); err != nil {
		t.Fatal(err)
	}
	_ = rootDB.Close()

	writeLines(t, filepath.Join(root, "conversations", "conv-migrating.db.migrating"), "not-a-db")

	childDB := openSynthDB(t, filepath.Join(root, "conversations", "conv-child.db"), false)
	createConvDBSchema(t, childDB)
	if _, err := childDB.Exec(`INSERT INTO gen_metadata (idx, data) VALUES (0, ?)`, encodeGenMeta(22, "claude-opus-5-5", nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := childDB.Exec(`INSERT INTO steps (idx, metadata) VALUES (1, ?)`, encodeStepMeta(synthStepMeta{
		createdAt: baseT.Add(2000 * time.Millisecond), finishedAt: baseT.Add(3250 * time.Millisecond),
		input: 250, output: 40, cacheWrite: 30, cacheRead: 50, responseID: "resp-shared", genIdx: &gen0,
	})); err != nil {
		t.Fatal(err)
	}
	_ = childDB.Close()

	malDB := openSynthDB(t, filepath.Join(root, "conversations", "conv-malformed.db"), false)
	createConvDBSchema(t, malDB)
	if _, err := malDB.Exec(`INSERT INTO gen_metadata (idx, data) VALUES (0, X'FFFFFFFFFFFF')`); err != nil {
		t.Fatal(err)
	}
	if _, err := malDB.Exec(`INSERT INTO steps (idx, metadata) VALUES (1, X'FFFFFFFFFF')`); err != nil {
		t.Fatal(err)
	}
	_ = malDB.Close()

	h := newHarness(t, []string{root}, nil, nil)
	ctx := t.Context()
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("Poll: %v", err)
	}

	rootOwner := "agy:" + provider.NativeKey("conv-root")
	rootMsgs, err := h.reader.ListMessages(ctx, rootOwner, query.MessageOptions{Limit: 10})
	if err != nil {
		t.Fatalf("ListMessages(root): %v", err)
	}
	if len(rootMsgs.Items) != 2 {
		t.Fatalf("root msgs len = %d, want 2", len(rootMsgs.Items))
	}
	rootTI := decodeTurnInfo(t, rootMsgs.Items[1])
	if rootTI.Turn.Model != "gemini-3.8-flash" {
		t.Fatalf("root turn model = %q, want gemini-3.8-flash", rootTI.Turn.Model)
	}
	if rootTI.Turn.DurationMS != 4500 {
		t.Fatalf("root turn durationMs = %d, want 4500 (lastStep.f7 - firstStep.f1)", rootTI.Turn.DurationMS)
	}
	if rootTI.Turn.Usage == nil || rootTI.Turn.Usage.Input != 680 || rootTI.Turn.Usage.CacheRead != 100 || rootTI.Turn.Usage.CacheWrite != 80 || rootTI.Turn.Usage.Output != 60 || rootTI.Turn.Usage.Total != 740 {
		t.Fatalf("root turn usage = %+v, want input=680 cr=100 cw=80 out=60 total=740", rootTI.Turn.Usage)
	}

	if len(rootMsgs.Items[1].Subsessions) != 1 {
		t.Fatalf("root subsessions = %+v, want 1 child subsession", rootMsgs.Items[1].Subsessions)
	}
	childSubID := rootMsgs.Items[1].Subsessions[0].ID
	childMsgs, err := h.reader.ListMessages(ctx, rootOwner, query.MessageOptions{Subsession: childSubID, Limit: 10})
	if err != nil {
		t.Fatalf("ListMessages(child): %v", err)
	}
	if len(childMsgs.Items) != 2 {
		t.Fatalf("child msgs len = %d, want 2", len(childMsgs.Items))
	}
	childTI := decodeTurnInfo(t, childMsgs.Items[1])
	if childTI.Turn.Model != "claude-opus-5-5" || childTI.Turn.DurationMS != 1250 {
		t.Fatalf("child turn = %+v, want model=claude-opus-5-5 durationMs=1250", childTI.Turn)
	}
	if childTI.Turn.Usage == nil || childTI.Turn.Usage.Input != 330 || childTI.Turn.Usage.CacheRead != 50 || childTI.Turn.Usage.CacheWrite != 30 || childTI.Turn.Usage.Output != 40 || childTI.Turn.Usage.Total != 370 {
		t.Fatalf("child turn usage = %+v, want input=330 cr=50 cw=30 out=40 total=370", childTI.Turn.Usage)
	}

	malMsgs, err := h.reader.ListMessages(ctx, "agy:"+provider.NativeKey("conv-malformed"), query.MessageOptions{Limit: 10})
	if err != nil || len(malMsgs.Items) != 2 || malMsgs.Items[1].Content != "still works" {
		t.Fatalf("malformed fallback = %+v err=%v", malMsgs, err)
	}

	lsRoot := t.TempDir()
	writeLines(t, transcriptPath(lsRoot, "conv-lsi", "transcript_full.jsonl"),
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\nhi\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "content": "hi back"},
	)
	lsDB := openSynthDB(t, filepath.Join(lsRoot, "conversations", "conv-lsi.db"), false)
	createConvDBSchema(t, lsDB)
	lastZero := 0
	if _, err := lsDB.Exec(`INSERT INTO gen_metadata (idx, data) VALUES (0, ?)`, encodeGenMeta(19, "gemini-4-argon-d", &lastZero)); err != nil {
		t.Fatal(err)
	}
	_ = lsDB.Close()
	hLSI := newHarness(t, []string{lsRoot}, nil, nil)
	if err := hLSI.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("Poll(lsi): %v", err)
	}
	lsMsgs, err := hLSI.reader.ListMessages(ctx, "agy:"+provider.NativeKey("conv-lsi"), query.MessageOptions{Limit: 10})
	if err != nil || len(lsMsgs.Items) != 2 {
		t.Fatalf("lsi msgs = %+v err=%v", lsMsgs, err)
	}
	if got := decodeTurnInfo(t, lsMsgs.Items[1]).Turn.Model; got != "gemini-4-argon" {
		t.Fatalf("last_step_index=0 -> step 1 model = %q, want gemini-4-argon", got)
	}

	for _, mode := range []string{"no-wal", "active-wal", "exited-wal", "orphan-wal"} {
		t.Run("M4_"+mode, func(t *testing.T) {
			mRoot := t.TempDir()
			writeLines(t, transcriptPath(mRoot, "conv-m4", "transcript_full.jsonl"),
				map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\nm4\n</USER_REQUEST>"},
				map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "content": "ok"},
			)
			convDir := filepath.Join(mRoot, "conversations")
			dbPath := filepath.Join(convDir, "conv-m4.db")
			wdb := openSynthDB(t, dbPath, mode != "no-wal")
			createConvDBSchema(t, wdb)
			if _, err := wdb.Exec(`INSERT INTO gen_metadata (idx, data) VALUES (0, ?)`, encodeGenMeta(19, "gemini-4-neon-n", nil)); err != nil {
				t.Fatal(err)
			}
			if _, err := wdb.Exec(`INSERT INTO steps (idx, metadata) VALUES (1, ?)`, encodeStepMeta(synthStepMeta{
				createdAt: baseT, finishedAt: baseT.Add(500 * time.Millisecond), input: 10, output: 5, cacheWrite: 7, genIdx: &gen0,
			})); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "no-wal", "exited-wal":
				_ = wdb.Close()
			case "orphan-wal":
				rawDB, err := os.ReadFile(dbPath)
				if err != nil {
					t.Fatal(err)
				}
				rawWAL, err := os.ReadFile(dbPath + "-wal")
				if err != nil {
					t.Fatal(err)
				}
				_ = wdb.Close()
				_ = os.Remove(dbPath + "-shm")
				_ = os.WriteFile(dbPath, rawDB, 0o600)
				_ = os.WriteFile(dbPath+"-wal", rawWAL, 0o600)
			case "active-wal":
				defer wdb.Close()
			}

			before := snapshotDir(t, convDir)
			mh := newHarness(t, []string{mRoot}, nil, nil)
			if err := mh.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
				t.Fatalf("Poll(%s): %v", mode, err)
			}
			after := snapshotDir(t, convDir)
			if before != after {
				t.Fatalf("M4 violation in %s: source dir mutated!\nbefore: %s\nafter:  %s", mode, before, after)
			}
			msgs, err := mh.reader.ListMessages(ctx, "agy:"+provider.NativeKey("conv-m4"), query.MessageOptions{Limit: 10})
			if err != nil || len(msgs.Items) != 2 {
				t.Fatalf("msgs(%s) = %+v err=%v", mode, msgs, err)
			}
			ti := decodeTurnInfo(t, msgs.Items[1])
			if ti.Turn.Model != "gemini-4-neon" || ti.Turn.DurationMS != 500 || ti.Turn.Usage == nil || ti.Turn.Usage.CacheWrite != 7 {
				t.Fatalf("M4(%s) turn = %+v, want model=gemini-4-neon dur=500 cw=7", mode, ti.Turn)
			}
		})
	}
}

func snapshotDir(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var parts []string
	for _, e := range entries {
		info, err := os.Stat(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		parts = append(parts, fmt.Sprintf("%s:%d:%d", e.Name(), info.Size(), info.ModTime().UnixNano()))
	}
	slices.Sort(parts)
	return strings.Join(parts, "|")
}

// 5. conversation_summaries.db 32-hop same-root CWD inheritance + $HOME//tmp filtering +
// conversations/<id>.meta + 200B title fallback + encrypted .db skipped (C10) +
// cross-root same-ID single-source selection (M8) + same-root parent isolation (M8) +
// late-arriving parent atomic reroot + MORNING_ANTIGRAVITY_ROOTS single env override.
func TestAgyMetadataInheritanceFilteringCrossRootIsolationAndEnvOverride(t *testing.T) {
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	rootA := filepath.Join(fakeHome, "rootA")
	rootB := filepath.Join(fakeHome, "rootB")
	baseT := time.Date(2026, 12, 20, 13, 0, 0, 0, time.UTC)

	t.Setenv(agy.EnvRoots, "")
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(fakeHome, ".config"))
	orcaBase := filepath.Join(fakeHome, ".config", "orca")
	if runtime.GOOS == "darwin" {
		orcaBase = filepath.Join(fakeHome, "Library", "Application Support", "orca")
	}
	slot32 := "0123456789abcdef0123456789abcdef"
	if err := os.MkdirAll(filepath.Join(orcaBase, "agy-sessions", slot32), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(orcaBase, "agy-sessions", "not-32-hex"), 0o755); err != nil {
		t.Fatal(err)
	}
	defaultRoots := agy.DefaultRoots()
	wantDefaults := []string{
		filepath.Join(fakeHome, ".gemini", "antigravity-cli"),
		filepath.Join(fakeHome, ".gemini", "antigravity-acp"),
		filepath.Join(fakeHome, ".gemini", "antigravity"),
		filepath.Join(orcaBase, "antigravity-agy-chat", "antigravity-acp"),
		filepath.Join(orcaBase, "antigravity-chat", "antigravity-acp"),
		filepath.Join(orcaBase, "agy-sessions", slot32),
	}
	if !slices.Equal(defaultRoots, wantDefaults) {
		t.Fatalf("DefaultRoots() = %v, want %v", defaultRoots, wantDefaults)
	}

	t.Setenv("AGY_HOME", filepath.Join(fakeHome, "ignored-agy-home"))
	t.Setenv("ANTIGRAVITY_HISTORY_ROOTS", filepath.Join(fakeHome, "ignored-orca-env"))
	t.Setenv(agy.EnvRoots, rootA+string(os.PathListSeparator)+rootB)
	gotRoots := agy.DefaultRoots()
	if !slices.Equal(gotRoots, []string{rootA, rootB}) {
		t.Fatalf("DefaultRoots() = %v, want [%s %s]", gotRoots, rootA, rootB)
	}
	if err := os.MkdirAll(rootA, 0o755); err != nil {
		t.Fatal(err)
	}
	if probePath, ok := config.ProbeSource("agy"); !ok || probePath != rootA {
		t.Fatalf("ProbeSource(agy) = (%q, %v), want (%q, true)", probePath, ok, rootA)
	}

	// Build a 32-hop ancestor chain (hop-0..hop-32) and a separate 33-hop ancestor chain (deep-0..deep-33)
	// where ancestors have no transcripts: hop-32 inherits hop-0's filtered CWD (32 hops),
	// while deep-33 (33 hops) exceeds the 32-hop limit and falls back to conversations/deep-33.meta!
	var sumRows [][6]string
	homeURI := "file://" + filepath.ToSlash(fakeHome)
	sumRows = append(sumRows,
		[6]string{"hop-0", "Ancestor", "", mustJSON(t, []string{homeURI, "file:///tmp/scratch", "file:///workspaces/inherited-repo"}), "", ""},
		[6]string{"deep-0", "DeepAncestor", "", `["file:///workspaces/too-deep"]`, "", ""},
	)
	for i := 1; i <= 32; i++ {
		parent := fmt.Sprintf("hop-%d", i-1)
		uris := `[]`
		if i == 32 {
			uris = mustJSON(t, []string{homeURI, "file:///private/tmp/bridge"})
		}
		sumRows = append(sumRows, [6]string{fmt.Sprintf("hop-%d", i), "", "", uris, parent, ""})
	}
	for i := 1; i <= 33; i++ {
		sumRows = append(sumRows, [6]string{fmt.Sprintf("deep-%d", i), "", "", `[]`, fmt.Sprintf("deep-%d", i-1), ""})
	}
	sumRows = append(sumRows, [6]string{"conv-dup", "TitleFromA", "", `["file:///workspaces/fromA"]`, "", ""})
	sumRows = append(sumRows, [6]string{"conv-orphan-cross", "CrossRootChild", "", `["file:///workspaces/childA"]`, "parent-in-B", "worker"})
	createSummariesDB(t, rootA, false, sumRows...)

	createSummariesDB(t, rootB, true,
		[6]string{"conv-dup", "TitleFromB", "", `["file:///workspaces/fromB"]`, "", ""},
		[6]string{"parent-in-B", "ParentInB", "", `["file:///workspaces/fromB"]`, "", ""},
	)

	longPrompt := strings.Repeat("A", 250)
	writeLines(t, transcriptPath(rootA, "hop-32", "transcript_full.jsonl"),
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\n" + longPrompt + "\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "content": "ok"},
	)
	writeLines(t, transcriptPath(rootA, "deep-33", "transcript_full.jsonl"),
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\nmeta fallback\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "content": "ok"},
	)
	writeLines(t, filepath.Join(rootA, "conversations", "deep-33.meta"), map[string]any{"cwd": "/workspaces/from-meta"})
	writeLines(t, transcriptPath(rootA, "conv-dup", "transcript.jsonl"),
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "from A tier3"},
	)
	writeLines(t, transcriptPath(rootA, "conv-orphan-cross", "transcript_full.jsonl"),
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\nchild A\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "content": "ok"},
	)
	encDB := openSynthDB(t, filepath.Join(rootA, "conversations", "conv-encrypted-only.db"), false)
	createConvDBSchema(t, encDB)
	_ = encDB.Close()

	writeLines(t, transcriptPath(rootB, "conv-dup", "transcript_full.jsonl"),
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\nfrom B tier1\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "content": "reply B"},
	)
	writeLines(t, transcriptPath(rootB, "parent-in-B", "transcript_full.jsonl"),
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\nparent B\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "content": "ok"},
	)

	h := newHarness(t, nil, nil, nil)
	ctx := t.Context()
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("Poll: %v", err)
	}

	if h.prov.EncryptedSkipped() != 1 {
		t.Fatalf("EncryptedSkipped = %d, want 1", h.prov.EncryptedSkipped())
	}
	if h.store.OwnerExists(ctx, "agy:"+provider.NativeKey("conv-encrypted-only")) {
		t.Fatal("encrypted-only .db without transcript must NOT be indexed")
	}

	sess32, err := h.reader.GetSession(ctx, "agy:"+provider.NativeKey("hop-32"))
	if err != nil {
		t.Fatalf("GetSession(hop-32): %v", err)
	}
	var p32 struct {
		CWD   string `json:"cwd"`
		Title string `json:"title"`
	}
	_ = json.Unmarshal(sess32.Payload, &p32)
	if p32.CWD != "/workspaces/inherited-repo" || len(p32.Title) != 200 {
		t.Fatalf("hop-32 payload = %+v (title len=%d), want cwd=/workspaces/inherited-repo len(title)=200", p32, len(p32.Title))
	}

	sess33, err := h.reader.GetSession(ctx, "agy:"+provider.NativeKey("deep-33"))
	if err != nil {
		t.Fatalf("GetSession(deep-33): %v", err)
	}
	var p33 struct {
		CWD string `json:"cwd"`
	}
	_ = json.Unmarshal(sess33.Payload, &p33)
	if p33.CWD != "/workspaces/from-meta" {
		t.Fatalf("deep-33 cwd = %q, want /workspaces/from-meta", p33.CWD)
	}

	sessDup, err := h.reader.GetSession(ctx, "agy:"+provider.NativeKey("conv-dup"))
	if err != nil {
		t.Fatalf("GetSession(conv-dup): %v", err)
	}
	var pDup struct {
		CWD   string `json:"cwd"`
		Title string `json:"title"`
	}
	_ = json.Unmarshal(sessDup.Payload, &pDup)
	if pDup.Title != "TitleFromB" || pDup.CWD != "/workspaces/fromB" {
		t.Fatalf("conv-dup mixed fields across roots: %+v, want TitleFromB + /workspaces/fromB", pDup)
	}

	if !h.store.OwnerExists(ctx, "agy:"+provider.NativeKey("conv-orphan-cross")) {
		t.Fatal("conv-orphan-cross should stay standalone (same-root parent isolation)")
	}
	if !h.store.OwnerExists(ctx, "agy:"+provider.NativeKey("parent-in-B")) {
		t.Fatal("parent-in-B should be its own owner")
	}

	rerootDir := t.TempDir()
	createSummariesDB(t, rerootDir, false,
		[6]string{"late-child", "Child", "", `["file:///workspaces/rr"]`, "late-parent", "sub"},
		[6]string{"late-parent", "Parent", "", `["file:///workspaces/rr"]`, "", ""},
	)
	writeLines(t, transcriptPath(rerootDir, "late-child", "transcript_full.jsonl"),
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "content": "<USER_REQUEST>\nchild work\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(2 * time.Second).Format(time.RFC3339), "content": "child done"},
	)
	hr := newHarness(t, []string{rerootDir}, nil, nil)
	if err := hr.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("Poll before parent: %v", err)
	}
	childOwner := "agy:" + provider.NativeKey("late-child")
	parentOwner := "agy:" + provider.NativeKey("late-parent")
	if !hr.store.OwnerExists(ctx, childOwner) {
		t.Fatal("expected late-child standalone before parent arrives")
	}
	writeLines(t, transcriptPath(rerootDir, "late-parent", "transcript_full.jsonl"),
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\nparent start\n</USER_REQUEST>"},
		map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(500 * time.Millisecond).Format(time.RFC3339), "content": "delegated"},
	)
	if err := hr.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("Poll after parent arrives: %v", err)
	}
	if hr.store.OwnerExists(ctx, childOwner) {
		t.Fatal("late-child standalone owner was not atomically removed on re-root")
	}
	if !hr.store.OwnerExists(ctx, parentOwner) {
		t.Fatal("late-parent unified owner missing after re-root")
	}
}

// 6. Live 2s hot update test: appending a step to transcript_full.jsonl + writing conversations/<id>.db-wal
// picks up served_model/cache_write/durationMs via Watcher.PollHot() and emits 1 created (then overwrite same step_index emits 1 updated).
func TestAgyLiveHotUpdateWithDBWAL(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	now := time.Now().UTC().Truncate(time.Second)
	convID := "conv-live"
	tPath := transcriptPath(root, convID, "transcript_full.jsonl")
	dbPath := filepath.Join(root, "conversations", convID+".db")

	writeLines(t, tPath,
		map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": now.Add(-10 * time.Second).Format(time.RFC3339), "content": "<USER_REQUEST>\ninitial prompt\n</USER_REQUEST>"},
	)
	wdb := openSynthDB(t, dbPath, true)
	defer wdb.Close()
	createConvDBSchema(t, wdb)
	if _, err := wdb.Exec(`INSERT INTO gen_metadata (idx, data) VALUES (0, ?)`, encodeGenMeta(19, "gemini-4-neon-n", nil)); err != nil {
		t.Fatal(err)
	}

	online := true
	onlineAt := now.Add(-2 * time.Second)
	h := newHarness(t, []string{root}, func() bool { return online }, func() time.Time { return onlineAt })
	ctx := t.Context()
	if err := h.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("cold Poll: %v", err)
	}
	h.pub.drain()

	watcher := scan.NewWatcher(h.prov.WatchPaths, time.Now)
	watcher.Sync()

	appendLine(t, tPath, map[string]any{
		"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "RUNNING",
		"created_at": now.Format(time.RFC3339), "input_tokens": 120, "output_tokens": 15, "content": "streaming",
	})
	gen0 := int64(0)
	if _, err := wdb.Exec(`INSERT INTO steps (idx, metadata) VALUES (1, ?)`, encodeStepMeta(synthStepMeta{
		createdAt: now, finishedAt: now.Add(850 * time.Millisecond), input: 120, output: 15, cacheWrite: 40, genIdx: &gen0,
	})); err != nil {
		t.Fatal(err)
	}

	mode, dirty := watcher.PollHot()
	if mode != scan.ModeActive || len(dirty) == 0 {
		t.Fatalf("PollHot = (%v, %v), want ModeActive with dirty transcript + db-wal", mode, dirty)
	}
	if err := h.sched.PollHotFiles(ctx, "agy", dirty); err != nil {
		t.Fatalf("PollHotFiles(create): %v", err)
	}
	evs := h.pub.drain()
	if len(evs) != 1 || evs[0].kind != store.EventCreated {
		t.Fatalf("events after append = %+v, want 1 created", evs)
	}
	ownerID := "agy:" + provider.NativeKey(convID)
	msgs, err := h.reader.ListMessages(ctx, ownerID, query.MessageOptions{Limit: 10})
	if err != nil || len(msgs.Items) != 2 {
		t.Fatalf("msgs = %+v err=%v", msgs, err)
	}
	ti := decodeTurnInfo(t, msgs.Items[1])
	if ti.Turn.Model != "gemini-4-neon" || ti.Turn.DurationMS != 850 || ti.Turn.Usage == nil || ti.Turn.Usage.CacheWrite != 40 || ti.Turn.Usage.Input != 160 {
		t.Fatalf("live WAL turn = %+v, want model=gemini-4-neon dur=850 cw=40 wireInput=160", ti.Turn)
	}

	appendLine(t, tPath, map[string]any{
		"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE",
		"created_at": now.Format(time.RFC3339), "input_tokens": 120, "output_tokens": 35, "content": "finalized response",
	})
	if _, err := wdb.Exec(`REPLACE INTO steps (idx, metadata) VALUES (1, ?)`, encodeStepMeta(synthStepMeta{
		createdAt: now, finishedAt: now.Add(1420 * time.Millisecond), input: 120, output: 35, cacheWrite: 40, genIdx: &gen0,
	})); err != nil {
		t.Fatal(err)
	}
	mode, dirty = watcher.PollHot()
	if mode != scan.ModeActive || len(dirty) == 0 {
		t.Fatalf("PollHot(2) = (%v, %v), want ModeActive", mode, dirty)
	}
	if err := h.sched.PollHotFiles(ctx, "agy", dirty); err != nil {
		t.Fatalf("PollHotFiles(update): %v", err)
	}
	evs = h.pub.drain()
	if len(evs) != 1 || evs[0].kind != store.EventUpdated {
		t.Fatalf("events after overwrite = %+v, want 1 updated", evs)
	}
	msgs, err = h.reader.ListMessages(ctx, ownerID, query.MessageOptions{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	ti2 := decodeTurnInfo(t, msgs.Items[1])
	if msgs.Items[1].Content != "finalized response" || ti2.Turn.DurationMS != 1420 || ti2.Turn.Usage.Output != 35 {
		t.Fatalf("updated msg = (%q, %+v)", msgs.Items[1].Content, ti2.Turn)
	}
}

// 7. Arbitrary-split incremental == full (C11), Index-Only zero-body check + ReadBodies,
// M6 unreadable member / FIFO isolation, M14/D4 64 MiB + malformed tolerant skip.
func TestAgySplitEquivalenceIndexOnlyM6IsolationAndM14Skip(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	baseT := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)

	sentinelUser := "SENTINEL_USER_BODY_NEVER_IN_DB_9911"
	sentinelThink := "SENTINEL_THINKING_NEVER_IN_DB_9922"
	sentinelArgs := "SENTINEL_TOOL_ARGS_NEVER_IN_DB_9933"
	sentinelOut := "SENTINEL_TOOL_OUTPUT_NEVER_IN_DB_9944"
	sentinelReply := "SENTINEL_REPLY_BODY_NEVER_IN_DB_9955"

	sampleLines := []string{
		mustJSON(t, map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\n" + sentinelUser + "\n</USER_REQUEST>"}),
		mustJSON(t, map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "RUNNING", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "model": "gemini-4-neon-high", "input_tokens": 50, "output_tokens": 5, "thinking": "draft think"}),
		mustJSON(t, map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "model": "gemini-4-neon-high", "input_tokens": 50, "output_tokens": 15, "thinking": sentinelThink, "tool_calls": []map[string]any{{"name": "read_file", "args": map[string]any{"Path": sentinelArgs}}}}),
		mustJSON(t, map[string]any{"step_index": 2, "source": "MODEL", "type": "GENERIC", "status": "DONE", "created_at": baseT.Add(2 * time.Second).Format(time.RFC3339), "content": "Created At: x\nCompleted At: y\n" + sentinelOut}),
		mustJSON(t, map[string]any{"step_index": 3, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(3 * time.Second).Format(time.RFC3339), "input_tokens": 80, "output_tokens": 25, "content": sentinelReply}),
		mustJSON(t, map[string]any{"step_index": 4, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Add(4 * time.Second).Format(time.RFC3339), "content": "<USER_REQUEST>\nsecond turn\n</USER_REQUEST>"}),
		mustJSON(t, map[string]any{"step_index": 5, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(5 * time.Second).Format(time.RFC3339), "input_tokens": 40, "output_tokens": 12, "content": "second reply"}),
	}

	fullRoot := t.TempDir()
	fullPath := transcriptPath(fullRoot, "conv-eq", "transcript_full.jsonl")
	writeLines(t, fullPath, anySlice(sampleLines)...)
	hFull := newHarness(t, []string{fullRoot}, nil, nil)
	if err := hFull.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
		t.Fatalf("full Poll: %v", err)
	}
	checkIndexOnly(t, hFull.home, sentinelUser, sentinelThink, sentinelArgs, sentinelOut, sentinelReply)

	t.Run("C11SplitEquivalence", func(t *testing.T) {
		t.Parallel()
		for split := 1; split < len(sampleLines); split++ {
			t.Run(fmt.Sprintf("split_%d", split), func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				incRoot := t.TempDir()
				incPath := transcriptPath(incRoot, "conv-eq", "transcript_full.jsonl")
				writeLines(t, incPath, anySlice(sampleLines[:split])...)
				hInc := newHarness(t, []string{incRoot}, nil, nil)
				if err := hInc.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
					t.Fatalf("split %d initial Poll: %v", split, err)
				}
				for _, line := range sampleLines[split:] {
					appendLine(t, incPath, line)
				}
				if err := hInc.sched.PollHotFiles(ctx, "agy", []string{incPath}); err != nil {
					t.Fatalf("split %d PollHotFiles: %v", split, err)
				}
				hRef := newHarness(t, []string{incRoot}, nil, nil)
				if err := hRef.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
					t.Fatalf("split %d ref full Poll: %v", split, err)
				}
				refRows := dumpMessageDigest(t, hRef.home)
				incRows := dumpMessageDigest(t, hInc.home)
				if !slices.Equal(refRows, incRows) {
					t.Fatalf("C11 split %d mismatch!\nfull: %v\ninc:  %v", split, refRows, incRows)
				}
			})
		}
	})

	t.Run("M6Isolation", func(t *testing.T) {
		t.Parallel()
		if runtime.GOOS == "windows" {
			return
		}
		ctx := t.Context()
		m6Root := t.TempDir()
		createSummariesDB(t, m6Root, false,
			[6]string{"m6-root", "M6", "", `["file:///workspaces/m6"]`, "", ""},
			[6]string{"m6-child", "M6 Child", "", `[]`, "m6-root", "sub"},
		)
		rootFile := transcriptPath(m6Root, "m6-root", "transcript_full.jsonl")
		childFile := transcriptPath(m6Root, "m6-child", "transcript_full.jsonl")
		writeLines(t, rootFile,
			map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\nm6 root\n</USER_REQUEST>"},
			map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "content": "m6 ok"},
		)
		writeLines(t, childFile,
			map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Add(2 * time.Second).Format(time.RFC3339), "content": "<USER_REQUEST>\nm6 child\n</USER_REQUEST>"},
			map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(3 * time.Second).Format(time.RFC3339), "content": "child ok"},
		)
		hm6 := newHarness(t, []string{m6Root}, nil, nil)
		if err := hm6.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
			t.Fatalf("m6 initial Poll: %v", err)
		}
		m6Owner := "agy:" + provider.NativeKey("m6-root")

		if err := os.Remove(childFile); err != nil {
			t.Fatal(err)
		}
		if !testutil.Mkfifo(t, childFile, 0o600) {
			t.Fatal("Mkfifo returned false on non-windows")
		}
		if err := hm6.sched.Poll(ctx, scan.ModeReconcile); err != nil {
			t.Fatalf("m6 FIFO Poll: %v", err)
		}
		msgs, err := hm6.reader.ListMessages(ctx, m6Owner, query.MessageOptions{Limit: 10})
		if err != nil || len(msgs.Items) != 2 || len(msgs.Items[1].Subsessions) != 1 {
			t.Fatalf("M6 FIFO dropped projection: msgs=%+v err=%v", msgs, err)
		}

		_ = os.Remove(childFile)
		writeLines(t, childFile, map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "hidden"})
		if err := os.Chmod(childFile, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(childFile, 0o600) })
		if err := hm6.sched.Poll(ctx, scan.ModeReconcile); err != nil {
			t.Fatalf("m6 chmod000 Poll: %v", err)
		}
		msgs, err = hm6.reader.ListMessages(ctx, m6Owner, query.MessageOptions{Limit: 10})
		if err != nil || len(msgs.Items) != 2 || len(msgs.Items[1].Subsessions) != 1 {
			t.Fatalf("M6 chmod000 dropped projection: msgs=%+v err=%v", msgs, err)
		}
	})

	t.Run("M14Skip", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		m14Root := t.TempDir()
		m14Path := transcriptPath(m14Root, "conv-m14", "transcript_full.jsonl")
		if err := os.MkdirAll(filepath.Dir(m14Path), 0o755); err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(m14Path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString(mustJSON(t, map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "created_at": baseT.Format(time.RFC3339), "content": "<USER_REQUEST>\nbefore skip\n</USER_REQUEST>"}) + "\n")
		_, _ = f.WriteString(mustJSON(t, map[string]any{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(time.Second).Format(time.RFC3339), "content": "turn1"}) + "\n")
		_, _ = f.WriteString(`{"step_index":2,"source":"USER_EXPLICIT","type":"USER_INPUT","content":"`)
		chunk1M := bytes.Repeat([]byte("x"), 1<<20)
		for range 65 {
			_, _ = f.Write(chunk1M)
		}
		_, _ = f.WriteString("\"}\n")
		_, _ = f.WriteString("{broken json\n")
		_, _ = f.WriteString(mustJSON(t, map[string]any{"step_index": 4, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": baseT.Add(5 * time.Second).Format(time.RFC3339), "content": "after skip"}) + "\n")
		_, _ = f.WriteString(`{"step_index":5,"source":"MODEL","type":"PLANNER_RESPONSE","content":"half`)
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}

		hm14 := newHarness(t, []string{m14Root}, nil, nil)
		if err := hm14.sched.Poll(ctx, scan.ModeDiscovery); err != nil {
			t.Fatalf("m14 Poll: %v", err)
		}
		m14Msgs, err := hm14.reader.ListMessages(ctx, "agy:"+provider.NativeKey("conv-m14"), query.MessageOptions{Limit: 10})
		if err != nil {
			t.Fatalf("ListMessages(m14): %v", err)
		}
		if len(m14Msgs.Items) != 3 {
			t.Fatalf("m14 messages len = %d, want 3", len(m14Msgs.Items))
		}
		if m14Msgs.Items[2].Content != "after skip" || !decodeTurnInfo(t, m14Msgs.Items[2]).InputMissing {
			t.Fatalf("m14 post-skip turn = (%q, %s), want content='after skip' and inputMissing=true", m14Msgs.Items[2].Content, string(m14Msgs.Items[2].Payload))
		}
		var skipped int
		db, err := sql.Open("sqlite", filepath.Join(hm14.home, "db", "sessions.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if err := db.QueryRow("SELECT skipped_records FROM source_files LIMIT 1").Scan(&skipped); err != nil {
			t.Fatal(err)
		}
		if skipped != 2 {
			t.Fatalf("skipped_records = %d, want 2 (1 oversized + 1 malformed)", skipped)
		}
	})
}

func anySlice(lines []string) []any {
	out := make([]any, len(lines))
	for i, l := range lines {
		out[i] = l
	}
	return out
}

func dumpMessageDigest(t *testing.T, home string) []string {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(home, "db", "sessions.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT id, subsession_id, source_time, type, status, reply_to, submessage_count, hex(content_version), string_or_hex FROM (
		SELECT id, subsession_id, source_time, type, status, reply_to, submessage_count, content_version, hex(turn_info) || ':' || hex(block_refs) AS string_or_hex
		FROM messages ORDER BY id
	)`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id, sub, typ, status, reply, cv, rest string
		var st, cnt int64
		if err := rows.Scan(&id, &sub, &st, &typ, &status, &reply, &cnt, &cv, &rest); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%s|%s|%d|%s|%s|%s|%d|%s|%s", id, sub, st, typ, status, reply, cnt, cv, rest))
	}
	return out
}

func checkIndexOnly(t *testing.T, home string, sentinels ...string) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(home, "db", "sessions.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT id, sender_id, sender_name, turn_info, block_refs FROM messages`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, sid, sname string
		var ti, br []byte
		if err := rows.Scan(&id, &sid, &sname, &ti, &br); err != nil {
			t.Fatal(err)
		}
		mr, err := store.DecodeBlockRefs(br, id, sid, sname)
		if err != nil {
			t.Fatalf("DecodeBlockRefs(%s): %v", id, err)
		}
		decoded, _ := json.Marshal(mr)
		combined := string(ti) + string(br) + string(decoded)
		for _, s := range sentinels {
			if strings.Contains(combined, s) {
				t.Fatalf("Index-Only violation: sentinel %q leaked into messages row %s", s, id)
			}
		}
	}
}
