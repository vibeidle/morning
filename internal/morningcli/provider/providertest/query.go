// Package providertest reads indexed source fixtures through the real query path.
package providertest

import (
	"database/sql"
	json "encoding/json/v2"
	"path/filepath"
	"testing"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/morningcli/provider/agy"
	"github.com/vibeidle/morning/internal/morningcli/provider/claude"
	"github.com/vibeidle/morning/internal/morningcli/provider/codex"
	"github.com/vibeidle/morning/internal/morningcli/provider/pi"
	"github.com/vibeidle/morning/internal/morningcli/query"
	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/store"
)

func reader(t *testing.T, db *sql.DB) *query.Reader {
	t.Helper()
	var sequence int
	var name, path, scope string
	if err := db.QueryRow("PRAGMA database_list").Scan(&sequence, &name, &path); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT scope FROM sessions LIMIT 1").Scan(&scope); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.Context(), filepath.Dir(filepath.Dir(path)), scope, zerolog.Nop(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	sources := []scan.Provider{claude.NewAt("", st), codex.NewAt("", st), pi.NewAt("", st), agy.NewAt(nil, st)}
	result, err := query.Open(t.Context(), st, query.SourceReaders(sources), nil, zerolog.Nop())
	if err != nil {
		_ = st.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = result.Close(); _ = st.Close() })
	return result
}

// Message returns a source-backed message selected by a static test predicate over index fields.
func Message(t *testing.T, db *sql.DB, where string, args ...any) []byte {
	t.Helper()
	var owner, id string
	if err := db.QueryRow("SELECT s.id, m.id FROM messages m JOIN sessions s ON s.pk = m.session_pk WHERE "+where, args...).Scan(&owner, &id); err != nil {
		t.Fatal(err)
	}
	message, err := reader(t, db).GetMessage(t.Context(), owner, id)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// Submessage returns the selected block through submessage.list from sessions.db block_refs.
func Submessage(t *testing.T, db *sql.DB, owner, message, id string) []byte {
	t.Helper()
	page, err := reader(t, db).ListSubmessages(t.Context(), owner, message, query.PageOptions{Limit: query.MaxLimit})
	if err != nil {
		t.Fatal(err)
	}
	for _, block := range page.Items {
		if block.ID != id {
			continue
		}
		raw, err := json.Marshal(block)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	t.Fatalf("submessage %s was absent from the source-backed page", id)
	return nil
}
