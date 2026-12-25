package store_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	_ "modernc.org/sqlite"

	"github.com/vibeidle/morning/internal/morningcli/store"
)

func openTestStore(t *testing.T, opts store.Options) (*store.Store, string) {
	t.Helper()
	home := t.TempDir()
	st, err := store.Open(context.Background(), home, "tester@host", zerolog.Nop(), opts)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st, home
}

func TestZeroTimeHelpers(t *testing.T) {
	t.Parallel()
	if got := store.TimeToUnixNano(time.Time{}); got != 0 {
		t.Fatalf("TimeToUnixNano(zero) = %d, want 0", got)
	}
	if got := store.UnixNanoToTime(0); !got.IsZero() {
		t.Fatalf("UnixNanoToTime(0) = %v, want zero", got)
	}
	ts := time.Date(2026, 1, 1, 10, 0, 5, 123456789, time.FixedZone("UTC+8", 8*3600))
	ns := store.TimeToUnixNano(ts)
	if back := store.UnixNanoToTime(ns); !back.Equal(ts.UTC()) || back.Location() != time.UTC {
		t.Fatalf("round-trip got %v, want %v", back, ts.UTC())
	}
}

// TestBlockRefsFullFieldRoundTrip validates M10 + M11 lossless binary BLOB encoding:
// every role/kind/status, DB table+keys, 8-byte digest, flag elisions, raw/zstd 256 B boundary, and unknown version error.
func TestBlockRefsFullFieldRoundTrip(t *testing.T) {
	t.Parallel()
	t1 := time.Date(2026, 1, 1, 10, 0, 1, 500, time.UTC)
	digestA := []byte{0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef}
	digestB := []byte{0xfe, 0xdc, 0xba, 0x98, 0x76, 0x54, 0x32, 0x10}

	msgID := "msg-1"
	msgSenderID := "agent:claude"
	msgSenderName := "claude-sonnet-4-6"

	roles := []string{"session", "turn", "compaction", "summary", "response", "completed", "input", "input:user_text", "block", "result"}
	statuses := []string{"pending", "running", "succeeded", "failed", "canceled", "interrupted", "custom_status"}

	msgRefs := []store.SourceRef{
		{
			FileID: "sess-1", Generation: 3, Offset: 128, Length: 64, Ordinal: 1,
			NativeID: msgID,
			Role:     "input:user_text", Kind: "user_message", Selector: 0,
			Digest: digestA,
		},
		{
			FileID: "conv.db", Generation: 2, Ordinal: 2,
			NativeID: "step-99",
			Role:     "session", Kind: "sqlite_step", Selector: 1,
			Table: "steps", Keys: []string{"conv-1", "99"},
		},
	}

	var blocks []store.BlockRef
	for i, role := range roles {
		st := statuses[i%len(statuses)]
		id := "blk-" + role
		nativeID := id
		step := id
		senderID := msgSenderID
		senderName := msgSenderName
		var usage, media []byte
		if i%2 == 1 {
			nativeID = "raw-" + role
			step = "step-" + role
			senderID = "agent:sub/worker"
			senderName = "worker"
			usage = []byte(`{"input":10500,"output":200}`)
			media = []byte(`[{"url":"media://file_123.png","type":"image"}]`)
		}
		blocks = append(blocks, store.BlockRef{
			ID:         id,
			NativeID:   nativeID,
			Position:   int64(i),
			SourceTime: t1.Add(time.Duration(i) * time.Second),
			Step:       step,
			Type:       "tool",
			Status:     st,
			SenderID:   senderID,
			SenderName: senderName,
			Usage:      usage,
			Media:      media,
			SourceRefs: []store.SourceRef{
				{
					FileID: "sess-1", Generation: 3, Offset: int64(256 + i*100), Length: 99, Ordinal: i + 3,
					NativeID: id, Role: role, Kind: "kind:" + role, Selector: i, Digest: digestB,
				},
			},
		})
	}

	smallBlob, err := store.EncodeBlockRefs(msgID, msgSenderID, msgSenderName, msgRefs[:1], nil)
	if err != nil {
		t.Fatalf("EncodeBlockRefs small: %v", err)
	}
	if len(smallBlob) == 0 || smallBlob[0] != 0x01 {
		t.Fatalf("small blob header = 0x%02x, want 0x01 (raw)", smallBlob[0])
	}
	smallDec, err := store.DecodeBlockRefs(smallBlob, msgID, msgSenderID, msgSenderName)
	if err != nil {
		t.Fatalf("DecodeBlockRefs small: %v", err)
	}
	if !reflect.DeepEqual(smallDec.MessageRefs, msgRefs[:1]) {
		t.Fatalf("small round-trip mismatch:\ngot  %+v\nwant %+v", smallDec.MessageRefs, msgRefs[:1])
	}

	largeBlob, err := store.EncodeBlockRefs(msgID, msgSenderID, msgSenderName, msgRefs, blocks)
	if err != nil {
		t.Fatalf("EncodeBlockRefs large: %v", err)
	}
	if largeBlob[0] != 0x81 {
		t.Fatalf("large blob header = 0x%02x, want 0x81 (zstd)", largeBlob[0])
	}
	largeDec, err := store.DecodeBlockRefs(largeBlob, msgID, msgSenderID, msgSenderName)
	if err != nil {
		t.Fatalf("DecodeBlockRefs large: %v", err)
	}
	if !reflect.DeepEqual(largeDec.MessageRefs, msgRefs) {
		t.Fatalf("msgRefs mismatch:\ngot  %+v\nwant %+v", largeDec.MessageRefs, msgRefs)
	}
	if !reflect.DeepEqual(largeDec.Blocks, blocks) {
		t.Fatalf("blocks mismatch:\ngot  %+v\nwant %+v", largeDec.Blocks, blocks)
	}

	for _, badVer := range []byte{0x00, 0x02, 0x7f, 0x82, 0xff} {
		_, err := store.DecodeBlockRefs([]byte{badVer, 0x00, 0x00}, msgID, msgSenderID, msgSenderName)
		if !errors.Is(err, store.ErrUnknownBlobVersion) {
			t.Fatalf("version 0x%02x: err = %v, want ErrUnknownBlobVersion", badVer, err)
		}
	}
}

func TestMetaDBThreeTablesLazyBatchAndRebuildInvariance(t *testing.T) {
	t.Parallel()
	st, home := openTestStore(t, store.Options{Agent: "claude"})

	metaDB, err := sql.Open("sqlite", store.MetaPath(home))
	if err != nil {
		t.Fatal(err)
	}
	defer metaDB.Close()
	rows, err := metaDB.Query(`SELECT name FROM sqlite_master WHERE type='table' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	rows.Close()
	wantTables := []string{"event_baselines", "identities", "install_meta"}
	if !reflect.DeepEqual(tables, wantTables) {
		t.Fatalf("meta.db tables = %v, want %v", tables, wantTables)
	}

	if err := st.WithIdentityBatch(context.Background(), func(ctx context.Context) error {
		return nil
	}); err != nil {
		t.Fatalf("empty WithIdentityBatch: %v", err)
	}

	// Allocate durable KindFile identity.
	var fileID string
	if err := st.WithIdentityBatch(context.Background(), func(ctx context.Context) error {
		var err error
		fileID, err = st.AssignIdentity(ctx, store.IdentityKey{
			Kind:       store.KindFile,
			Agent:      "claude",
			NativeKey:  []byte("img-1"),
			NativeText: "img-1",
			Scope:      st.ChannelScope(),
		})
		return err
	}); err != nil {
		t.Fatalf("AssignIdentity: %v", err)
	}
	if fileID == "" {
		t.Fatal("allocated empty fileID")
	}

	gen1 := st.Generation()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	for _, p := range []string{store.SessionsPath(home), store.SessionsPath(home) + "-wal", store.SessionsPath(home) + "-shm"} {
		_ = os.Remove(p)
	}
	st2, err := store.Open(context.Background(), home, "tester@host", zerolog.Nop(), store.Options{Agent: "claude"})
	if err != nil {
		t.Fatalf("reopen after rebuild: %v", err)
	}
	defer st2.Close()
	if st2.Generation() != gen1+1 {
		t.Fatalf("generation = %d, want %d", st2.Generation(), gen1+1)
	}
	gotID, err := st2.AssignIdentity(context.Background(), store.IdentityKey{
		Kind:       store.KindFile,
		Agent:      "claude",
		NativeKey:  []byte("img-1"),
		NativeText: "img-1",
		Scope:      st2.ChannelScope(),
	})
	if err != nil || gotID != fileID {
		t.Fatalf("fileID after rebuild = %q (err=%v), want %q", gotID, err, fileID)
	}

	gen2 := st2.Generation()
	if err := st2.Close(); err != nil {
		t.Fatal(err)
	}
	bumpDB, err := sql.Open("sqlite", store.SessionsPath(home))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bumpDB.ExecContext(context.Background(), `UPDATE index_meta SET value = 'v1-clean/p999' WHERE key = 'schema'`); err != nil {
		_ = bumpDB.Close()
		t.Fatal(err)
	}
	if err := bumpDB.Close(); err != nil {
		t.Fatal(err)
	}
	st3, err := store.Open(context.Background(), home, "tester@host", zerolog.Nop(), store.Options{Agent: "claude"})
	if err != nil {
		t.Fatalf("reopen after schema bump: %v", err)
	}
	defer st3.Close()
	if st3.Generation() != gen2+1 {
		t.Fatalf("generation after schema bump = %d, want %d", st3.Generation(), gen2+1)
	}
}

func TestEmptyPlaceholderCleanupAndPrepareBudgetAndReaderCache(t *testing.T) {
	t.Parallel()
	st, home := openTestStore(t, store.Options{Agent: "claude"})
	ctx := context.Background()

	if err := st.DiscoverPlaceholders(ctx, []store.SessionPlaceholder{
		{ID: "claude:empty-sess", NativeID: "empty-sess", LastMessageTime: time.Now().UTC()},
		{ID: "claude:real-sess", NativeID: "real-sess", LastMessageTime: time.Now().UTC()},
	}); err != nil {
		t.Fatalf("DiscoverPlaceholders: %v", err)
	}

	ver := [8]byte{1, 2, 3, 4, 5, 6, 7, 8}
	_, err := st.CommitBatch(ctx, []*store.SessionWrite{
		{OwnerID: "claude:empty-sess", NativeID: "empty-sess"},
		{
			OwnerID: "claude:real-sess", NativeID: "real-sess", IndexingState: "indexed",
			LastMessageTime: time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC),
			Payload:         []byte(`{"agent":"claude","title":"Real"}`),
			Messages: []store.MessageWrite{{
				ID: "m1", SenderID: "user:tester@host", SenderName: "tester@host", IsSelf: true,
				Type: "text", TextBytes: 5, ContentVersion: ver, Media: []byte("[]"), Subsessions: []byte("[]"),
			}},
		},
	}, false)
	if err != nil {
		t.Fatalf("CommitBatch: %v", err)
	}

	owners, err := st.SessionOwnerIDs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(owners, []string{"claude:real-sess"}) {
		t.Fatalf("owners = %v, want [claude:real-sess] (empty placeholder must be deleted)", owners)
	}

	if got := st.PrepareCount(); got >= 15 || got == 0 {
		t.Fatalf("PrepareCount = %d, want 1..14", got)
	}

	rdb, err := store.OpenSessionsReadOnly(ctx, store.SessionsPath(home), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer rdb.Close()
	var cacheSize int
	if err := rdb.QueryRowContext(ctx, "PRAGMA cache_size").Scan(&cacheSize); err != nil {
		t.Fatal(err)
	}
	if cacheSize == -65536 {
		t.Fatalf("reader pool must NOT set cache_size=-65536 (M16), got %d", cacheSize)
	}

	if err := st.BeginBulkLoad(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st.EndBulkLoad(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st.IdleMaintenance(ctx); err != nil {
		t.Fatal(err)
	}

	ver2 := [8]byte{9, 9, 9, 9, 9, 9, 9, 9}
	diffs, err := st.CommitBatch(ctx, []*store.SessionWrite{{
		OwnerID: "claude:real-sess", NativeID: "real-sess", IndexingState: "indexed",
		LastMessageTime: time.Date(2026, 1, 1, 10, 0, 1, 0, time.UTC),
		Payload:         []byte(`{"agent":"claude","title":"Real"}`),
		Messages: []store.MessageWrite{{
			ID: "m1", SenderID: "user:tester@host", SenderName: "tester@host", IsSelf: true,
			Type: "text", TextBytes: 6, ContentVersion: ver2, Media: []byte("[]"), Subsessions: []byte("[]"),
		}},
	}}, true)
	if err != nil {
		t.Fatalf("CommitBatch diff: %v", err)
	}
	if len(diffs) != 1 || !diffs[0].OldExists || !bytes.Equal(diffs[0].OldVersion[:], ver[:]) || !bytes.Equal(diffs[0].NewVersion[:], ver2[:]) {
		t.Fatalf("unexpected diff: %+v", diffs)
	}
}

// TestM1LegacyMetaDBUpgrade reproduces M1: opening a legacy 4-table meta.db (with published_messages and
// TIME-typed event_baselines.established_at) must preserve identities & generation, drop legacy tables,
// recreate clean integer event_baselines, bump generation on sessions.db rebuild, and succeed on Baseline/EnsureBaseline.
func TestM1LegacyMetaDBUpgrade(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	home := t.TempDir()
	dbDir := filepath.Join(home, "db")
	if err := os.MkdirAll(dbDir, 0o755); err != nil {
		t.Fatal(err)
	}

	legacyMeta, err := sql.Open("sqlite", store.MetaPath(home))
	if err != nil {
		t.Fatal(err)
	}
	legacyDDL := `
CREATE TABLE install_meta (key text PRIMARY KEY, value text NOT NULL DEFAULT '');
CREATE TABLE identities (
	kind text, agent text, native_key text, scope text NOT NULL DEFAULT '',
	native_text text NOT NULL DEFAULT '', visible_id text NOT NULL, assigned_at time NOT NULL,
	PRIMARY KEY (kind, agent, native_key, scope)
);
CREATE TABLE event_baselines (source text PRIMARY KEY, generation bigint NOT NULL, established_at time NOT NULL);
CREATE TABLE published_messages (
	source text, owner_id text, message_id text, version text NOT NULL DEFAULT '', published_at time NOT NULL,
	PRIMARY KEY (source, owner_id, message_id)
);
INSERT INTO install_meta (key, value) VALUES ('generation', '3');
INSERT INTO identities (kind, agent, native_key, scope, native_text, visible_id, assigned_at)
	VALUES ('file', 'claude', '696d672d31', 'tester@host', 'img-1', 'file_legacy001', '2026-01-01 10:00:00+00:00');
INSERT INTO event_baselines (source, generation, established_at)
	VALUES ('claude', 3, '2026-01-01 10:00:00+00:00');
INSERT INTO published_messages (source, owner_id, message_id, version, published_at)
	VALUES ('claude', 'claude:s1', 'm1', 'abc', '2026-01-01 10:00:00+00:00');
`
	if _, err := legacyMeta.ExecContext(ctx, legacyDDL); err != nil {
		t.Fatal(err)
	}
	tx, err := legacyMeta.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	pad := strings.Repeat("x", 1024)
	for i := range 2000 {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO published_messages (source, owner_id, message_id, version, published_at) VALUES ('codex', ?, ?, ?, '2026-01-01 10:00:00+00:00')`,
			fmt.Sprintf("codex:s%d", i), fmt.Sprintf("m%d", i), pad,
		); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := legacyMeta.Close(); err != nil {
		t.Fatal(err)
	}
	beforeInfo, err := os.Stat(store.MetaPath(home))
	if err != nil {
		t.Fatal(err)
	}
	if beforeInfo.Size() < 1<<20 {
		t.Fatalf("expected bloated legacy meta.db >= 1 MiB before upgrade, got %d bytes", beforeInfo.Size())
	}

	legacySess, err := sql.Open("sqlite", store.SessionsPath(home))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacySess.ExecContext(ctx, `CREATE TABLE index_meta (build bigint, key text, value text); INSERT INTO index_meta VALUES (0, 'schema', '14');`); err != nil {
		t.Fatal(err)
	}
	if err := legacySess.Close(); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(ctx, home, "tester@host", zerolog.Nop(), store.Options{Agent: "claude"})
	if err != nil {
		t.Fatalf("store.Open on legacy meta.db failed: %v", err)
	}
	defer st.Close()

	if st.Generation() != 4 {
		t.Fatalf("generation = %d, want 4", st.Generation())
	}
	gotID, err := st.AssignIdentity(ctx, store.IdentityKey{
		Kind:       store.KindFile,
		Agent:      "claude",
		NativeKey:  []byte("img-1"),
		NativeText: "img-1",
		Scope:      "tester@host",
	})
	if err != nil || gotID != "file_legacy001" {
		t.Fatalf("preserved identity = (%q, %v), want file_legacy001", gotID, err)
	}
	if _, _, err := st.Baseline(ctx, "claude"); err != nil {
		t.Fatalf("Baseline after legacy upgrade failed: %v", err)
	}
	if err := st.EnsureBaseline(ctx, "claude"); err != nil {
		t.Fatalf("EnsureBaseline after legacy upgrade failed: %v", err)
	}
	b, ok, err := st.Baseline(ctx, "claude")
	if err != nil || !ok || b.Generation != 4 || b.EstablishedAt.IsZero() {
		t.Fatalf("Baseline after EnsureBaseline = (%+v, %v, %v)", b, ok, err)
	}

	checkDB, err := sql.Open("sqlite", store.MetaPath(home))
	if err != nil {
		t.Fatal(err)
	}
	defer checkDB.Close()
	rows, err := checkDB.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	rows.Close()
	wantTables := []string{"event_baselines", "identities", "install_meta"}
	if !reflect.DeepEqual(tables, wantTables) {
		t.Fatalf("meta.db tables after upgrade = %v, want %v", tables, wantTables)
	}
	var freelist int
	if err := checkDB.QueryRowContext(ctx, `PRAGMA freelist_count`).Scan(&freelist); err != nil {
		t.Fatal(err)
	}
	if freelist != 0 {
		t.Fatalf("meta.db freelist_count after one-time VACUUM = %d, want 0", freelist)
	}
	afterInfo, err := os.Stat(store.MetaPath(home))
	if err != nil {
		t.Fatal(err)
	}
	if afterInfo.Size() >= beforeInfo.Size()/4 {
		t.Fatalf("meta.db did not shrink after dropping published_messages: before=%d after=%d", beforeInfo.Size(), afterInfo.Size())
	}
}

// TestM10UnknownBlockRefsTriggersRebuild reproduces M10:
// an unknown block_refs version byte (0xff) stored in sessions.db must trigger silent drop-and-rebuild (generation++).
func TestM10UnknownBlockRefsTriggersRebuild(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, home := openTestStore(t, store.Options{Agent: "claude"})
	gen1 := st.Generation()

	_, err := st.CommitBatch(ctx, []*store.SessionWrite{{
		OwnerID: "claude:s1", NativeID: "s1", IndexingState: "indexed",
		LastMessageTime: time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC),
		Payload:         []byte(`{"agent":"claude"}`),
		Messages: []store.MessageWrite{{
			ID: "m1", SenderID: "user:tester@host", SenderName: "tester@host", IsSelf: true,
			Type: "text", TextBytes: 5, ContentVersion: [8]byte{1}, Media: []byte("[]"), Subsessions: []byte("[]"),
			SourceRefs: []store.SourceRef{{FileID: "s1", Generation: 1, Offset: 0, Length: 10, Ordinal: 1, Role: "input"}},
		}},
	}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	rawDB, err := sql.Open("sqlite", store.SessionsPath(home))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawDB.ExecContext(ctx, `UPDATE messages SET block_refs = x'ff'`); err != nil {
		t.Fatal(err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatal(err)
	}

	st2, err := store.Open(ctx, home, "tester@host", zerolog.Nop(), store.Options{Agent: "claude"})
	if err != nil {
		t.Fatalf("store.Open after unknown block_refs: %v", err)
	}
	defer st2.Close()
	if st2.Generation() != gen1+1 {
		t.Fatalf("generation = %d, want %d (must rebuild on unknown block_refs version)", st2.Generation(), gen1+1)
	}
	owners, err := st2.SessionOwnerIDs(ctx)
	if err != nil || len(owners) != 0 {
		t.Fatalf("owners after rebuild = %v (err=%v), want empty", owners, err)
	}
}

// TestM13CommitBatchRequiresVerifiedBaseRevisionsForIncrementalSkip verifies M13 directly at the store layer:
// equal source generation alone MUST NOT skip replacing block_refs when Incremental=false OR BaseRevisions is stale.
func TestM13CommitBatchRequiresVerifiedBaseRevisionsForIncrementalSkip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, home := openTestStore(t, store.Options{Agent: "claude"})
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)

	readOffset := func() int64 {
		t.Helper()
		db, err := sql.Open("sqlite", store.SessionsPath(home))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var blob []byte
		if err := db.QueryRowContext(ctx, `SELECT block_refs FROM messages WHERE id = 'a1'`).Scan(&blob); err != nil {
			t.Fatal(err)
		}
		mr, err := store.DecodeBlockRefs(blob, "a1", "agent:claude", "Claude")
		if err != nil {
			t.Fatal(err)
		}
		return mr.Blocks[0].SourceRefs[0].Offset
	}

	makeWrite := func(gen, offset int64, inc bool, base map[string]store.SourceBase) *store.SessionWrite {
		return &store.SessionWrite{
			OwnerID: "claude:s1", NativeID: "s1", IndexingState: "indexed",
			LastMessageTime: t0, Payload: []byte(`{"agent":"claude"}`),
			Incremental:   inc,
			BaseRevisions: base,
			Sources: []store.SourceFile{{
				LogicalID: "s1", Path: "/tmp/s1.jsonl", Format: "jsonl", NativeID: "s1", Generation: gen,
			}},
			Messages: []store.MessageWrite{{
				ID: "a1", SenderID: "agent:claude", SenderName: "Claude",
				Type: "text", TextBytes: 5, ContentVersion: [8]byte{9, 9, 9, 9, 9, 9, 9, 9},
				Media: []byte("[]"), Subsessions: []byte("[]"),
				Blocks: []store.BlockRef{{
					ID: "a1.0", NativeID: "a1.0", Position: 0, Type: "text", Status: "succeeded",
					SenderID: "agent:claude", SenderName: "Claude",
					SourceRefs: []store.SourceRef{{FileID: "s1", Generation: gen, Offset: offset, Length: 20, Ordinal: 2, Role: "block"}},
				}},
			}},
		}
	}

	if _, err := st.CommitBatch(ctx, []*store.SessionWrite{makeWrite(2, 94, false, nil)}, false); err != nil {
		t.Fatal(err)
	}
	if got := readOffset(); got != 94 {
		t.Fatalf("initial offset = %d, want 94", got)
	}

	if _, err := st.CommitBatch(ctx, []*store.SessionWrite{makeWrite(2, 105, false, nil)}, false); err != nil {
		t.Fatal(err)
	}
	if got := readOffset(); got != 105 {
		t.Fatalf("M13 regression (Incremental=false): offset = %d, want 105", got)
	}

	if _, err := st.CommitBatch(ctx, []*store.SessionWrite{makeWrite(2, 120, true, map[string]store.SourceBase{"s1": {Generation: 2, Revision: 1}})}, false); err != nil {
		t.Fatal(err)
	}
	if got := readOffset(); got != 120 {
		t.Fatalf("M13 regression (stale BaseRevisions): offset = %d, want 120", got)
	}

	if _, err := st.CommitBatch(ctx, []*store.SessionWrite{makeWrite(2, 999, true, map[string]store.SourceBase{"s1": {Generation: 2, Revision: 3}})}, false); err != nil {
		t.Fatal(err)
	}
	if got := readOffset(); got != 120 {
		t.Fatalf("expected verified incremental continuation to skip rewriting unchanged row (offset=120), got %d", got)
	}
}

func TestR2M3AbsorbedOwnersPreserveDiffVersionsAndOwnerIndexed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	home := t.TempDir()
	st, err := store.Open(ctx, home, "tester@host", zerolog.Nop(), store.Options{Agent: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	t0 := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
	if err := st.DiscoverPlaceholders(ctx, []store.SessionPlaceholder{{
		ID: "codex:child", NativeID: "child", LastMessageTime: t0, Payload: []byte(`{}`),
	}}); err != nil {
		t.Fatal(err)
	}
	if !st.OwnerExists(ctx, "codex:child") || st.OwnerIndexed(ctx, "codex:child") {
		t.Fatalf("placeholder state: OwnerExists=%v OwnerIndexed=%v, want true/false",
			st.OwnerExists(ctx, "codex:child"), st.OwnerIndexed(ctx, "codex:child"))
	}

	childVer := [8]byte{1, 2, 3, 4, 5, 6, 7, 8}
	if _, err := st.CommitBatch(ctx, []*store.SessionWrite{{
		OwnerID: "codex:child", NativeID: "child", IndexingState: "indexed", LastMessageTime: t0,
		Payload: []byte(`{}`),
		Messages: []store.MessageWrite{{
			ID: "child-msg-1", Type: "text", ContentVersion: childVer, Media: []byte("[]"), Subsessions: []byte("[]"),
		}},
	}}, true); err != nil {
		t.Fatal(err)
	}
	if !st.OwnerIndexed(ctx, "codex:child") {
		t.Fatal("expected codex:child OwnerIndexed=true after commit")
	}

	parentVer := [8]byte{9, 9, 9, 9, 9, 9, 9, 9}
	diffs, err := st.CommitBatch(ctx, []*store.SessionWrite{
		{OwnerID: "codex:child", RemoveOwner: true},
		{
			OwnerID: "codex:parent", NativeID: "parent", IndexingState: "indexed", LastMessageTime: t0,
			Payload:        []byte(`{}`),
			AbsorbedOwners: []string{"codex:child"},
			Messages: []store.MessageWrite{
				{ID: "parent-msg-1", Type: "text", ContentVersion: parentVer, Media: []byte("[]"), Subsessions: []byte("[]")},
				{ID: "child-msg-1", Type: "text", ContentVersion: childVer, Media: []byte("[]"), Subsessions: []byte("[]")},
			},
		},
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	byID := make(map[string]store.MessageDiff, len(diffs))
	for _, d := range diffs {
		byID[d.MessageID] = d
	}
	if byID["parent-msg-1"].OldExists {
		t.Fatal("expected parent-msg-1 OldExists=false")
	}
	if !byID["child-msg-1"].OldExists || byID["child-msg-1"].OldVersion != childVer {
		t.Fatalf("absorbed child-msg-1 diff = %+v, want OldExists=true OldVersion=%x", byID["child-msg-1"], childVer)
	}
}

func TestR3DeleteOwnersAndRemoveMissingSessionPreserveReferencedSources(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, _ := openTestStore(t, store.Options{Agent: "pi"})
	t0 := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)

	sharedSource := store.SourceFile{
		LogicalID: "renamed.jsonl", Path: "/tmp/renamed.jsonl", Format: "jsonl",
		NativeID: "replacement", Generation: 2, Size: 100, ModifiedNS: store.TimeToUnixNano(t0),
	}
	unreferencedSource := store.SourceFile{
		LogicalID: "orphan.jsonl", Path: "/tmp/orphan.jsonl", Format: "jsonl",
		NativeID: "parent", Generation: 1, Size: 50, ModifiedNS: store.TimeToUnixNano(t0),
	}
	_, err := st.CommitBatch(ctx, []*store.SessionWrite{
		{
			OwnerID: "pi:parent", NativeID: "parent", IndexingState: "indexed", LastMessageTime: t0,
			Payload:    []byte(`{}`),
			SourceRefs: []store.SourceRef{{FileID: "renamed.jsonl", Generation: 1, Role: "session"}},
			Messages:   []store.MessageWrite{{ID: "m1", Type: "text", Media: []byte("[]"), Subsessions: []byte("[]")}},
			Sources:    []store.SourceFile{unreferencedSource},
		},
		{
			OwnerID: "pi:replacement", NativeID: "replacement", IndexingState: "indexed", LastMessageTime: t0,
			Payload:    []byte(`{}`),
			SourceRefs: []store.SourceRef{{FileID: "renamed.jsonl", Generation: 2, Role: "session"}},
			Messages:   []store.MessageWrite{{ID: "m2", Type: "text", Media: []byte("[]"), Subsessions: []byte("[]")}},
			Sources:    []store.SourceFile{sharedSource},
		},
	}, false)
	if err != nil {
		t.Fatalf("CommitBatch setup: %v", err)
	}

	if err := st.DeleteOwners(ctx, []string{"pi:parent"}, []string{"renamed.jsonl", "orphan.jsonl"}); err != nil {
		t.Fatalf("DeleteOwners: %v", err)
	}
	if st.OwnerExists(ctx, "pi:parent") {
		t.Fatal("expected pi:parent to be deleted")
	}
	if !st.OwnerExists(ctx, "pi:replacement") {
		t.Fatal("expected pi:replacement to remain")
	}
	if _, found, err := st.Source(ctx, "orphan.jsonl"); err != nil || found {
		t.Fatalf("orphan.jsonl found=%v err=%v, want false", found, err)
	}
	sf, found, err := st.Source(ctx, "renamed.jsonl")
	if err != nil || !found || sf.NativeID != "replacement" {
		t.Fatalf("shared renamed.jsonl after DeleteOwners = %+v found=%v err=%v", sf, found, err)
	}

	if _, err := st.CommitBatch(ctx, []*store.SessionWrite{{
		OwnerID: "pi:stale", NativeID: "stale", IndexingState: "indexed", LastMessageTime: t0,
		Payload:    []byte(`{}`),
		SourceRefs: []store.SourceRef{{FileID: "renamed.jsonl", Generation: 1, Role: "session"}},
		Messages:   []store.MessageWrite{{ID: "m3", Type: "text", Media: []byte("[]"), Subsessions: []byte("[]")}},
	}}, false); err != nil {
		t.Fatalf("CommitBatch stale: %v", err)
	}
	removed, err := st.RemoveMissingSession(ctx, store.SessionRow{ID: "pi:stale"}, []store.SourceFile{sf}, func() (bool, error) {
		return true, nil
	})
	if err != nil || !removed {
		t.Fatalf("RemoveMissingSession = (%v, %v), want (true, nil)", removed, err)
	}
	if st.OwnerExists(ctx, "pi:stale") {
		t.Fatal("expected pi:stale to be deleted")
	}
	if _, found, err := st.Source(ctx, "renamed.jsonl"); err != nil || !found {
		t.Fatalf("shared renamed.jsonl after RemoveMissingSession found=%v err=%v, want true", found, err)
	}

	if _, err := st.CommitBatch(ctx, []*store.SessionWrite{
		{OwnerID: "pi:old-tx", RemoveOwner: true, RemovedSources: []string{"renamed.jsonl"}},
		{
			OwnerID: "pi:replacement", NativeID: "replacement", IndexingState: "indexed", LastMessageTime: t0,
			Payload:    []byte(`{}`),
			SourceRefs: []store.SourceRef{{FileID: "renamed.jsonl", Generation: 3, Role: "session"}},
			Messages:   []store.MessageWrite{{ID: "m2", Type: "text", Media: []byte("[]"), Subsessions: []byte("[]")}},
			Sources:    []store.SourceFile{{LogicalID: "renamed.jsonl", Path: "/tmp/renamed.jsonl", Format: "jsonl", NativeID: "replacement", Generation: 3, Size: 120, ModifiedNS: store.TimeToUnixNano(t0)}},
		},
	}, false); err != nil {
		t.Fatalf("CommitBatch same-tx: %v", err)
	}
	if got, found, err := st.Source(ctx, "renamed.jsonl"); err != nil || !found || got.Generation != 3 {
		t.Fatalf("same-tx renamed.jsonl = %+v found=%v err=%v, want gen=3", got, found, err)
	}
	if count := st.PrepareCount(); count >= 15 {
		t.Fatalf("PrepareCount = %d, want < 15", count)
	}
}
