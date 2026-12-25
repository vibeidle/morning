package agent_test

import (
	"encoding/json/v2"
	"fmt"
	"reflect"
	"testing"
	"time"

	"gorm.io/gorm"

	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/trace"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestAgentWritesRollbackAfterWrite(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"append-read-session", "append-content", "append-entry", "finish-entry", "compaction-session"} {
		t.Run(stage, func(t *testing.T) {
			databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
				ctx := t.Context()
				store := agentdb.New(h)
				session, err := store.Resolve(ctx, "", "", "")
				if err != nil {
					t.Fatal(err)
				}
				oldContent := agentdb.NewContent(session.ID, "text", []byte("original summary"))
				oldCompact, err := sqltype.ParseJSON([]byte(`{"coveredThroughSeq":1,"tokensBefore":10,"tokensAfter":5}`))
				if err != nil {
					t.Fatal(err)
				}
				anchor := agentmodel.Entry{SessionID: session.ID, Kind: "compaction", Status: "succeeded", ContentID: oldContent.ID, Compaction: oldCompact}
				if err := store.Append(ctx, &anchor, oldContent); err != nil {
					t.Fatal(err)
				}
				if err := store.ActivateCompaction(ctx, anchor); err != nil {
					t.Fatal(err)
				}
				entry := agentmodel.Entry{SessionID: session.ID, Kind: "compaction", Status: "succeeded", ContentID: oldContent.ID, Compaction: oldCompact}
				if stage == "finish-entry" {
					entry.Status = "running"
				}
				if err := store.Append(ctx, &entry); err != nil {
					t.Fatal(err)
				}
				beforeSession, err := store.Session(ctx, session.ID)
				if err != nil || beforeSession.LastSeq != 2 || beforeSession.CompactionID != anchor.ID {
					t.Fatalf("initial session = %+v, %v", beforeSession, err)
				}
				beforeEntry, err := store.Entry(ctx, entry.ID)
				if err != nil {
					t.Fatal(err)
				}
				newContent := agentdb.NewContent(session.ID, "text", []byte("replacement summary"))
				newCompact, err := sqltype.ParseJSON([]byte(`{"coveredThroughSeq":2,"tokensBefore":20,"tokensAfter":7}`))
				if err != nil {
					t.Fatal(err)
				}
				injected := errors.ErrInternal.New("agent write failed")
				fail := true
				callback := func(tx *gorm.DB) {
					if fail {
						tx.AddError(injected)
					}
				}
				switch stage {
				case "append-read-session":
					err = h.Write().Callback().Query().Before("gorm:query").Register("test:agent-read", callback)
				case "append-content", "append-entry":
					table := "trace_contents"
					if stage == "append-entry" {
						table = "agent_session_entries"
					}
					err = h.Write().Callback().Create().Before("gorm:create").Register("test:agent-create", func(tx *gorm.DB) {
						if tx.Statement.Table == table {
							callback(tx)
						}
					})
				case "finish-entry", "compaction-session":
					table := "agent_session_entries"
					if stage == "compaction-session" {
						table = "agent_sessions"
					}
					err = h.Write().Callback().Update().Before("gorm:update").Register("test:agent-update", func(tx *gorm.DB) {
						if tx.Statement.Table == table {
							callback(tx)
						}
					})
				}
				if err != nil {
					t.Fatal(err)
				}
				var appended agentmodel.Entry
				write := func() error {
					switch stage {
					case "finish-entry":
						updated := beforeEntry
						updated.ContentID, updated.Status = newContent.ID, "succeeded"
						return store.Finish(ctx, updated, newContent)
					case "compaction-session":
						updated := beforeEntry
						updated.Compaction = newCompact
						return store.ActivateCompaction(ctx, updated)
					default:
						appended = agentmodel.Entry{SessionID: session.ID, Kind: "message", Role: "user", Source: "input", Status: "succeeded", ContentID: newContent.ID}
						return store.Append(ctx, &appended, newContent)
					}
				}
				if err := write(); !errors.Is(err, injected) {
					t.Fatalf("post-write failure = %v", err)
				}
				fail = false
				gotSession, err := store.Session(ctx, session.ID)
				if err != nil || !reflect.DeepEqual(gotSession, beforeSession) {
					t.Fatalf("failure changed session seq/anchor: %+v, %v", gotSession, err)
				}
				gotEntry, err := store.Entry(ctx, entry.ID)
				if err != nil || !reflect.DeepEqual(gotEntry, beforeEntry) {
					t.Fatalf("failure changed original entry: %+v, %v", gotEntry, err)
				}
				contents, err := gorm.G[trace.Content](h.Read()).Where("agent_session_id = ?", session.ID).Find(ctx)
				if err != nil || len(contents) != 1 || contents[0].ID != oldContent.ID || contents[0].Data != "original summary" {
					t.Fatalf("failure left orphan content: %+v, %v", contents, err)
				}
				entries, err := store.Entries(ctx, session.ID, "", 0, 0, 10)
				if err != nil || len(entries) != 2 {
					t.Fatalf("failure left appended entry: %+v, %v", entries, err)
				}
				if err := write(); err != nil {
					t.Fatal(err)
				}
				gotSession, err = store.Session(ctx, session.ID)
				if err != nil {
					t.Fatal(err)
				}
				if stage == "compaction-session" {
					gotEntry, err = store.Entry(ctx, entry.ID)
					if err != nil {
						t.Fatal(err)
					}
					compact, err := gotEntry.Compaction.Decode[agentmodel.Compaction]()
					if err != nil || compact.CoveredThroughSeq != 2 || compact.TokensBefore != 20 || compact.TokensAfter != 7 || gotSession.CompactionID != entry.ID || gotSession.LastSeq != 2 {
						t.Fatalf("compaction recovery = %+v, %+v, %v", gotSession, compact, err)
					}
				} else {
					id, wantSeq := appended.ID, int64(3)
					if stage == "finish-entry" {
						id, wantSeq = entry.ID, 2
					}
					gotEntry, err = store.Entry(ctx, id)
					if err != nil || gotEntry.Seq != wantSeq || gotEntry.Status != "succeeded" || gotEntry.ContentID != newContent.ID || gotSession.LastSeq != wantSeq || gotSession.CompactionID != anchor.ID {
						t.Fatalf("write recovery = %+v, %+v, %v", gotSession, gotEntry, err)
					}
					content, err := store.Content(ctx, newContent.ID)
					if err != nil || content.Data != "replacement summary" {
						t.Fatalf("recovery content = %+v, %v", content, err)
					}
				}
			})
		})
	}
}

func TestStoreMessagesBatchesContentReads(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		ctx := t.Context()
		store := agentdb.New(h)
		session, err := store.Resolve(ctx, "", "", "")
		if err != nil {
			t.Fatal(err)
		}
		appendMessages := func(role, source, status string, raw, modelRaw []llm.Message) {
			t.Helper()
			data, err := json.Marshal(raw)
			if err != nil {
				t.Fatal(err)
			}
			content := agentdb.NewContent(session.ID, "json", data)
			contents := []trace.Content{content}
			entry := agentmodel.Entry{SessionID: session.ID, Kind: "message", Role: role, Source: source, Status: status, ContentID: content.ID}
			if len(modelRaw) > 0 {
				mdata, err := json.Marshal(modelRaw)
				if err != nil {
					t.Fatal(err)
				}
				mcontent := agentdb.NewContent(session.ID, "json", mdata)
				entry.ModelContentID = mcontent.ID
				contents = append(contents, mcontent)
			}
			if err := store.Append(ctx, &entry, contents...); err != nil {
				t.Fatal(err)
			}
		}
		appendMessages("user", "input", "succeeded", []llm.Message{llm.TextMessage(llm.RoleUser, "u1")}, nil)
		appendMessages("assistant", "model", "succeeded", []llm.Message{llm.TextMessage(llm.RoleAssistant, "a1")}, nil)
		appendMessages("assistant", "model", "failed", []llm.Message{llm.TextMessage(llm.RoleAssistant, "skip-failed")}, nil)
		appendMessages("user", "input", "succeeded", []llm.Message{llm.TextMessage(llm.RoleUser, "raw-u2")}, []llm.Message{llm.TextMessage(llm.RoleUser, "model-u2")})
		appendMessages("assistant", "model", "succeeded", []llm.Message{llm.TextMessage(llm.RoleAssistant, "a2")}, nil)
		appendMessages("user", "input", "succeeded", []llm.Message{llm.TextMessage(llm.RoleUser, "u3")}, nil)

		contentQueries := 0
		if err := h.Read().Callback().Query().After("gorm:query").Register("test:count-content-queries", func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == "trace_contents" {
				contentQueries++
			}
		}); err != nil {
			t.Fatal(err)
		}

		got, rows, err := store.Messages(ctx, session.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 6 {
			t.Fatalf("entries = %d, want 6", len(rows))
		}
		wantTexts := []string{"u1", "a1", "model-u2", "a2", "u3"}
		if len(got) != len(wantTexts) {
			t.Fatalf("messages = %d, want %d: %+v", len(got), len(wantTexts), got)
		}
		for i, want := range wantTexts {
			if got[i].Text() != want {
				t.Fatalf("message[%d] = %q, want %q", i, got[i].Text(), want)
			}
		}
		if contentQueries != 1 {
			t.Fatalf("trace_contents queries = %d, want 1 (batched)", contentQueries)
		}
	})
}

func TestStoreMessagesHandlesBeyondSQLiteVariableLimit(t *testing.T) {
	t.Parallel()
	databasetest.RunSQLite(t, func(t *testing.T, h *database.Handle) {
		ctx := t.Context()
		store := agentdb.New(h)
		session, err := store.Resolve(ctx, "", "", "")
		if err != nil {
			t.Fatal(err)
		}
		const count = 32766
		now := sqltype.NormalizeTime(time.Now())
		if err := h.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := tx.Exec(`
				WITH RECURSIVE seq(n) AS (
					SELECT 1
					UNION ALL
					SELECT n + 1 FROM seq WHERE n < ?
				)
				INSERT INTO trace_contents (id, run_id, agent_session_id, format, data, bytes, created_at)
				SELECT
					printf('tct_%026d', n),
					'',
					?,
					'json',
					'[{"role":"user","parts":[{"type":"text","text":"m-' || n || '"}]}]',
					length('[{"role":"user","parts":[{"type":"text","text":"m-' || n || '"}]}]'),
					?
				FROM seq
			`, count, session.ID, now).Error; err != nil {
				return err
			}
			if err := tx.Exec(`
				WITH RECURSIVE seq(n) AS (
					SELECT 1
					UNION ALL
					SELECT n + 1 FROM seq WHERE n < ?
				)
				INSERT INTO agent_session_entries (
					id, session_id, seq, input_entry_id, host_message_id, consumed_by,
					kind, role, source, run_id, step_run_id,
					content_id, request_content_id, model_content_id, assistant_entry_id,
					provider_call_id, tool_id, model_id, provider_id, forward_id,
					reported_model, provider_request_id, status, error, cancel_requested, created_at
				)
				SELECT
					printf('age_%026d', n), ?, n, '', '', '',
					'message', 'user', 'input', '', '',
					printf('tct_%026d', n), '', '', '',
					'', '', '', '', '',
					'', '', 'succeeded', '', 0, ?
				FROM seq
			`, count, session.ID, now).Error; err != nil {
				return err
			}
			return tx.Model(&agentmodel.Session{}).Where("id = ?", session.ID).Update("last_seq", count).Error
		}); err != nil {
			t.Fatal(err)
		}

		contentQueries := 0
		if err := h.Read().Callback().Query().After("gorm:query").Register("test:count-large-content-queries", func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == "trace_contents" {
				contentQueries++
			}
		}); err != nil {
			t.Fatal(err)
		}

		got, rows, err := store.Messages(ctx, session.ID)
		if err != nil {
			t.Fatalf("Messages(%d entries): %v", count, err)
		}
		if len(rows) != count || len(got) != count {
			t.Fatalf("rows=%d messages=%d, want %d", len(rows), len(got), count)
		}
		for i := range count {
			want := fmt.Sprintf("m-%d", i+1)
			if got[i].Text() != want {
				t.Fatalf("message[%d] = %q, want %q", i, got[i].Text(), want)
			}
		}
		if contentQueries < 2 || contentQueries > 100 {
			t.Fatalf("trace_contents queries = %d, want bounded batches in [2, 100]", contentQueries)
		}
	})
}
