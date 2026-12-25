package workspace

import (
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace/table"
	"github.com/vibeidle/morning/pkg/database"
)

func TestCompactCursorV3CompatAndTrimSpace(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, _ := f.table("/data/cursor_v3.data", `{"fields":[{"name":"Title","kind":"text","primary":true},{"name":"Category","kind":"select","config":{"options":[{"name":"Alpha"},{"name":"Beta"}]}},{"name":"Tags","kind":"multiSelect","config":{"options":[{"name":"Red"},{"name":"Blue"}]}}]}`)
		r := f.batch("", insert(id,
			record{"Title": "Row 1", "Category": "Alpha", "Tags": []string{"Red", "Blue"}},
			record{"Title": "Row 2", "Category": "Beta", "Tags": []string{"Blue"}},
			record{"Title": "Row 3", "Category": "Alpha", "Tags": []string{"Red"}},
		))
		mustStatus(t, r, "")

		page1 := f.page(id, record{"limit": 1, "keys": "name"})
		if !page1.Pagination.HasMoreAfter || page1.Pagination.AfterCursor == "" {
			t.Fatalf("expected after cursor on page 1, got %+v", page1.Pagination)
		}
		cursor := page1.Pagination.AfterCursor
		if len(cursor) > 120 {
			t.Fatalf("expected v=3 compact cursor <= 120 chars, got %d chars: %q", len(cursor), cursor)
		}

		page2 := f.page(id, record{"limit": 1, "keys": "name", "after": "  " + cursor + " \n"})
		if len(page2.Items) != 1 || page2.Items[0].RowID != r.Items[1].RowID {
			t.Fatalf("expected row 2 after trimmed cursor, got %+v", page2.Items)
		}

		_, err := f.s.Rows(f.ctx, wire(t, id), wire(t, record{"limit": 1, "after": cursor[:len(cursor)-10]}))
		if b := business(err); b == nil || b.Code != "invalid_cursor" || !strings.Contains(b.Message, "Pass after_cursor verbatim") {
			t.Fatalf("expected invalid_cursor with recovery hint, got %v", err)
		}

		_, err = f.s.Rows(f.ctx, wire(t, id), wire(t, record{"limit": 1, "keys": "name", "compact": true, "after": cursor}))
		if b := business(err); b == nil || b.Code != "cursor_stale" || !strings.Contains(b.Message, "View or query changed") {
			t.Fatalf("expected View or query changed cursor_stale, got %v", err)
		}

		v3Bytes, err := base64.RawURLEncoding.Strict().DecodeString(cursor)
		if err != nil {
			t.Fatalf("decode v3 cursor: %v", err)
		}
		rawV3, ok := decodeCompactPageAnchor(v3Bytes)
		if !ok || rawV3.V != pageCursorVersion {
			t.Fatalf("expected v=%d compact cursor, ok=%v parsed=%+v", pageCursorVersion, ok, rawV3)
		}
		var fullDigest string
		if err := f.s.tableRead(f.ctx, wire(t, id), func(u *writeUnit, tbl *writeTable) error {
			fieldIDs, err := selectedFields(tbl, nil)
			if err != nil {
				return err
			}
			var bound = []jsontext.Value{}
			var sorts []model.TableSort
			var expand []expansion
			fullDigest, err = digest([]any{"rows", tbl.ETag(), base.WorkspaceViewID(""), "", bound, sorts, fieldIDs, expand, false, "", "name", true, false})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		v2Anchor := pageAnchor{
			Version:    pageCursorVersionV2,
			Table:      id,
			Definition: page1.DefinitionETag,
			Digest:     fullDigest,
			Generation: rawV3.G,
			Values:     rawV3.K,
		}
		v2Raw, err := json.Marshal(v2Anchor)
		if err != nil {
			t.Fatal(err)
		}
		v2Cursor := base64.RawURLEncoding.EncodeToString(v2Raw)
		page2FromV2 := f.page(id, record{"limit": 1, "keys": "name", "after": v2Cursor})
		if len(page2FromV2.Items) != 1 || page2FromV2.Items[0].RowID != r.Items[1].RowID {
			t.Fatalf("v=2 cursor backward compat failed: %+v", page2FromV2.Items)
		}

		_, _, err = f.s.EditFields(f.ctx, wire(t, id), wire(t, record{
			"ifDefinitionETag": page1.DefinitionETag,
			"ops":              []record{{"op": "add", "field": record{"name": "Note", "kind": "text"}}},
		}), "")
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.s.Rows(f.ctx, wire(t, id), wire(t, record{"limit": 1, "keys": "name", "after": cursor}))
		if b := business(err); b == nil || b.Code != "cursor_stale" || !strings.Contains(b.Message, "Table or definition changed") {
			t.Fatalf("expected Table or definition changed cursor_stale for v=3, got %v", err)
		}
		_, err = f.s.Rows(f.ctx, wire(t, id), wire(t, record{"limit": 1, "keys": "name", "after": v2Cursor}))
		if b := business(err); b == nil || b.Code != "cursor_stale" || !strings.Contains(b.Message, "Table or definition changed") {
			t.Fatalf("expected Table or definition changed cursor_stale for v=2, got %v", err)
		}
	})
}

func TestRowsCompactModeOmitsRowMetaAndProjectsSelectNames(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, _ := f.table("/data/compact_rows.data", `{"fields":[{"name":"Title","kind":"text","primary":true},{"name":"Category","kind":"select","config":{"options":[{"name":"Alpha"},{"name":"Beta"}]}},{"name":"Tags","kind":"multiSelect","config":{"options":[{"name":"Red"},{"name":"Blue"}]}}]}`)
		r := f.batch("", insert(id,
			record{"Title": "Item 1", "Category": "Alpha", "Tags": []string{"Red", "Blue"}},
			record{"Title": "Item 2", "Category": "Beta", "Tags": []string{"Blue"}},
		))
		mustStatus(t, r, "")

		normal := f.page(id, record{"keys": "name"})
		if len(normal.Items) != 2 || normal.Items[0].RowID == "" || normal.Items[0].ETag == "" {
			t.Fatalf("default mode must keep rowID and etag: %+v", normal.Items)
		}
		var normalCat string
		if err := json.Unmarshal(normal.Items[0].Values["Category"], &normalCat); err != nil || !strings.HasPrefix(normalCat, "opt_") {
			t.Fatalf("default mode must keep option IDs, got %q (err=%v)", normalCat, err)
		}

		compactPage := f.page(id, record{"keys": "name", "compact": true})
		if len(compactPage.Items) != 2 {
			t.Fatalf("expected 2 compact items, got %d", len(compactPage.Items))
		}
		encoded, err := json.Marshal(compactPage.Items)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(encoded), `"rowID"`) || strings.Contains(string(encoded), `"etag"`) {
			t.Fatalf("compact mode must omit rowID and etag, got %s", string(encoded))
		}
		var gotCat string
		if err := json.Unmarshal(compactPage.Items[0].Values["Category"], &gotCat); err != nil || gotCat != "Alpha" {
			t.Fatalf("compact mode select got %q (err=%v), want Alpha", gotCat, err)
		}
		var gotTags []string
		if err := json.Unmarshal(compactPage.Items[0].Values["Tags"], &gotTags); err != nil || len(gotTags) != 2 || gotTags[0] != "Red" || gotTags[1] != "Blue" {
			t.Fatalf("compact mode multiSelect got %v (err=%v), want [Red Blue]", gotTags, err)
		}

		exactCompact := f.exact(id, record{"rows": []any{r.Items[1].RowID}, "keys": "name", "compact": true})
		if len(exactCompact.Items) != 1 || exactCompact.Items[0].Row == nil {
			t.Fatalf("expected 1 exact compact row, got %+v", exactCompact.Items)
		}
		var exactCat string
		if err := json.Unmarshal(exactCompact.Items[0].Row.Values["Category"], &exactCat); err != nil || exactCat != "Beta" {
			t.Fatalf("exact compact select got %q (err=%v), want Beta", exactCat, err)
		}
		if exactCompact.Items[0].Row.RowID != "" || exactCompact.Items[0].Row.ETag != "" {
			t.Fatalf("exact compact must omit rowID/etag: %+v", exactCompact.Items[0].Row)
		}
	})
}

func TestCompactModeIdentityProjectionDefaultRefsOmissionAndRedaction(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		f := fixture(t, store, h)
		f.s.SetRedactionKey([]byte("compact-redaction-test-key-32byte"))

		chVis, err := store.EnsureChannel(ctx, "discord", "compact-vis")
		if err != nil {
			t.Fatal(err)
		}
		chSec, err := store.EnsureChannel(ctx, "discord", "compact-sec")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: chVis.ID, ID: "alice_src", Name: "Alice Visible"}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: chVis.ID, ID: "bob_src", Name: " \u200b "}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: chVis.ID, ID: "hangul_filler_src", Name: "\u3164\u3164\u3164"}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: chVis.ID, ID: "braille_blank_src", Name: "\u2800"}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: chSec.ID, ID: "sec_user", Name: "Secret Agent"}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveGroup(ctx, model.Group{ChannelID: chSec.ID, ID: "sec_grp", Name: "Top Secret VIP"}, nil); err != nil {
			t.Fatal(err)
		}

		aliceURI := uri.FormatIdentityURI(string(chVis.ID), model.IdentityKindContact, "alice_src")
		bobURI := uri.FormatIdentityURI(string(chVis.ID), model.IdentityKindContact, "bob_src")
		hangulFillerURI := uri.FormatIdentityURI(string(chVis.ID), model.IdentityKindContact, "hangul_filler_src")
		brailleBlankURI := uri.FormatIdentityURI(string(chVis.ID), model.IdentityKindContact, "braille_blank_src")
		ghostURI := uri.FormatIdentityURI(string(chVis.ID), model.IdentityKindContact, "ghost_src")
		secUserURI := uri.FormatIdentityURI(string(chSec.ID), model.IdentityKindContact, "sec_user")
		secGroupURI := uri.FormatIdentityURI(string(chSec.ID), model.IdentityKindGroup, "sec_grp")

		id, _ := f.table("/data/compact_identities.data", `{
			"fields": [
				{"name": "Title", "kind": "text", "primary": true},
				{"name": "Category", "kind": "select", "config": {"options": [{"name": "Alpha"}, {"name": "Beta"}]}},
				{"name": "Owner", "kind": "identity"},
				{"name": "Participants", "kind": "identity", "config": {"multiple": true}}
			]
		}`)
		r := f.batch("", insert(id,
			record{"Title": "Row 1", "Category": "Alpha", "Owner": aliceURI, "Participants": []string{aliceURI, bobURI, hangulFillerURI, brailleBlankURI, ghostURI, secUserURI}},
			record{"Title": "Row 2", "Category": "Beta", "Owner": secGroupURI, "Participants": []string{secGroupURI, aliceURI}},
			record{"Title": "Row 3", "Category": "Alpha", "Owner": hangulFillerURI, "Participants": []string{brailleBlankURI}},
		))
		mustStatus(t, r, "")

		normal := f.page(id, record{"keys": "name"})
		var normalOwner string
		if err := json.Unmarshal(normal.Items[0].Values["Owner"], &normalOwner); err != nil || normalOwner != aliceURI {
			t.Fatalf("non-compact Owner got %q (err=%v), want %q", normalOwner, err, aliceURI)
		}
		if normal.Refs == nil || normal.Refs.Identities[aliceURI].Name != "Alice Visible" {
			t.Fatalf("non-compact must include resolved refs, got %+v", normal.Refs)
		}

		compactPage := f.page(id, record{"keys": "name", "compact": true})
		if compactPage.Refs != nil {
			t.Fatalf("compact:true must omit top-level refs by default, got %+v", compactPage.Refs)
		}
		compactRaw, err := json.Marshal(compactPage)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(compactRaw), `"refs"`) {
			t.Fatalf("compact:true serialized refs unexpectedly: %s", compactRaw)
		}
		var owner0, owner1, owner2 string
		if err := json.Unmarshal(compactPage.Items[0].Values["Owner"], &owner0); err != nil || owner0 != "Alice Visible" {
			t.Fatalf("compact Owner[0] got %q (err=%v), want Alice Visible", owner0, err)
		}
		if err := json.Unmarshal(compactPage.Items[1].Values["Owner"], &owner1); err != nil || owner1 != "Top Secret VIP" {
			t.Fatalf("compact Owner[1] got %q (err=%v), want Top Secret VIP", owner1, err)
		}
		if err := json.Unmarshal(compactPage.Items[2].Values["Owner"], &owner2); err != nil || owner2 != "hangul_filler_src" {
			t.Fatalf("compact Owner[2] with U+3164 name got %q (err=%v), want hangul_filler_src", owner2, err)
		}
		var parts0 []string
		if err := json.Unmarshal(compactPage.Items[0].Values["Participants"], &parts0); err != nil {
			t.Fatalf("unmarshal compact Participants[0]: %v", err)
		}
		wantParts0 := []string{"Alice Visible", "bob_src", "hangul_filler_src", "braille_blank_src", "ghost_src", "Secret Agent"}
		if !slices.Equal(parts0, wantParts0) {
			t.Fatalf("compact Participants[0] got %v, want %v", parts0, wantParts0)
		}
		var parts2 []string
		if err := json.Unmarshal(compactPage.Items[2].Values["Participants"], &parts2); err != nil {
			t.Fatalf("unmarshal compact Participants[2]: %v", err)
		}
		if !slices.Equal(parts2, []string{"braille_blank_src"}) {
			t.Fatalf("compact Participants[2] with U+2800 name got %v, want [braille_blank_src]", parts2)
		}

		compactP1 := f.page(id, record{"keys": "name", "compact": true, "limit": 1})
		if !compactP1.Pagination.HasMoreAfter || compactP1.Pagination.AfterCursor == "" {
			t.Fatalf("expected compact page 1 cursor, got %+v", compactP1.Pagination)
		}
		if _, err := f.s.Rows(f.ctx, wire(t, id), wire(t, record{"keys": "name", "compact": true, "refs": true, "limit": 1, "after": compactP1.Pagination.AfterCursor})); err == nil {
			t.Fatalf("expected cursor_stale when changing compact default refs to refs:true")
		} else if b := business(err); b == nil || b.Code != "cursor_stale" {
			t.Fatalf("expected cursor_stale, got %v", err)
		}

		compactWithRefs := f.page(id, record{"keys": "name", "compact": true, "refs": true})
		if compactWithRefs.Refs == nil || compactWithRefs.Refs.Identities[aliceURI].Name != "Alice Visible" || compactWithRefs.Refs.Identities[secGroupURI].Name != "Top Secret VIP" {
			t.Fatalf("compact:true with refs:true must populate refs.identities, got %+v", compactWithRefs.Refs)
		}
		if len(compactWithRefs.Refs.Options) == 0 {
			t.Fatalf("compact:true with refs:true must populate refs.options, got %+v", compactWithRefs.Refs)
		}
		var refsOwner0 string
		if err := json.Unmarshal(compactWithRefs.Items[0].Values["Owner"], &refsOwner0); err != nil || refsOwner0 != "Alice Visible" {
			t.Fatalf("compact+refs Owner[0] got %q, want Alice Visible", refsOwner0)
		}

		exactCompact := f.exact(id, record{"rows": []any{r.Items[0].RowID}, "keys": "name", "compact": true})
		if exactCompact.Refs != nil {
			t.Fatalf("Exact compact:true must omit refs by default, got %+v", exactCompact.Refs)
		}
		var exactOwner string
		if err := json.Unmarshal(exactCompact.Items[0].Row.Values["Owner"], &exactOwner); err != nil || exactOwner != "Alice Visible" {
			t.Fatalf("Exact compact Owner got %q, want Alice Visible", exactOwner)
		}
		var exactParts []string
		if err := json.Unmarshal(exactCompact.Items[0].Row.Values["Participants"], &exactParts); err != nil || !slices.Equal(exactParts, wantParts0) {
			t.Fatalf("Exact compact Participants got %v (err=%v), want %v", exactParts, err, wantParts0)
		}

		exactCompactRefs := f.exact(id, record{"rows": []any{r.Items[0].RowID}, "keys": "name", "compact": true, "refs": true})
		if exactCompactRefs.Refs == nil || exactCompactRefs.Refs.Identities[aliceURI].Name != "Alice Visible" {
			t.Fatalf("Exact compact:true with refs:true must populate refs, got %+v", exactCompactRefs.Refs)
		}

		restrictedCtx := auth.WithPrincipal(ctx, auth.NewAPIKeyPrincipal(auth.APIKeyGrant{
			ID:                 "key_vis_only",
			WorkspaceRead:      true,
			ChannelPermissions: []base.ChannelPermission{{ChannelID: string(chVis.ID), ReadOnly: true}},
		}))
		restrictedPage, err := f.s.Rows(restrictedCtx, wire(t, id), wire(t, record{"keys": "name", "compact": true}))
		if err != nil {
			t.Fatalf("restricted compact Rows: %v", err)
		}
		if restrictedPage.Refs != nil {
			t.Fatalf("restricted compact Rows must omit refs by default, got %+v", restrictedPage.Refs)
		}
		restrictedRaw, err := json.Marshal(restrictedPage)
		if err != nil {
			t.Fatal(err)
		}
		for _, forbidden := range []string{"Top Secret VIP", "Secret Agent", string(chSec.ID)} {
			if strings.Contains(string(restrictedRaw), forbidden) {
				t.Fatalf("restricted compact Rows leaked unauthorized %q in payload: %s", forbidden, restrictedRaw)
			}
		}
		var rOwner0, rOwner1 string
		if err := json.Unmarshal(restrictedPage.Items[0].Values["Owner"], &rOwner0); err != nil || rOwner0 != "Alice Visible" {
			t.Fatalf("restricted Owner[0] got %q, want Alice Visible", rOwner0)
		}
		if err := json.Unmarshal(restrictedPage.Items[1].Values["Owner"], &rOwner1); err != nil || !strings.HasPrefix(rOwner1, "morning://redacted/") {
			t.Fatalf("restricted Owner[1] must be redacted URI, got %q", rOwner1)
		}
		var rParts0 []string
		if err := json.Unmarshal(restrictedPage.Items[0].Values["Participants"], &rParts0); err != nil || len(rParts0) != 6 {
			t.Fatalf("restricted Participants[0] got %v (err=%v)", rParts0, err)
		}
		if rParts0[0] != "Alice Visible" || rParts0[1] != "bob_src" || rParts0[2] != "hangul_filler_src" || rParts0[3] != "braille_blank_src" || rParts0[4] != "ghost_src" || !strings.HasPrefix(rParts0[5], "morning://redacted/") {
			t.Fatalf("restricted Participants[0] unexpected values: %v", rParts0)
		}

		restrictedExact, err := f.s.Exact(restrictedCtx, wire(t, id), wire(t, record{"rows": []any{r.Items[0].RowID, r.Items[1].RowID}, "keys": "name", "compact": true, "refs": true}))
		if err != nil {
			t.Fatalf("restricted compact Exact: %v", err)
		}
		restrictedExactRaw, err := json.Marshal(restrictedExact)
		if err != nil {
			t.Fatal(err)
		}
		for _, forbidden := range []string{"Top Secret VIP", "Secret Agent", string(chSec.ID)} {
			if strings.Contains(string(restrictedExactRaw), forbidden) {
				t.Fatalf("restricted compact Exact leaked unauthorized %q in payload: %s", forbidden, restrictedExactRaw)
			}
		}
		if restrictedExact.Refs == nil || restrictedExact.Refs.Identities[aliceURI].Name != "Alice Visible" {
			t.Fatalf("restricted compact Exact refs:true missing visible identity: %+v", restrictedExact.Refs)
		}
		if _, leaked := restrictedExact.Refs.Identities[secGroupURI]; leaked {
			t.Fatalf("restricted compact Exact refs:true leaked secret group: %+v", restrictedExact.Refs)
		}
	})
}

func TestCompactModePageSizeCalculationMeasuresProjectedPayload(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		f := fixture(t, store, h)

		ch, err := store.EnsureChannel(ctx, "discord", "compact-size-channel-0123456789")
		if err != nil {
			t.Fatal(err)
		}
		var participantURIs []string
		for i := range 30 {
			srcID := fmt.Sprintf("user_long_source_identifier_0123456789_%02d", i)
			if err := store.SaveContact(ctx, model.Contact{
				ChannelID: ch.ID,
				ID:        srcID,
				Name:      fmt.Sprintf("U%02d", i),
			}); err != nil {
				t.Fatal(err)
			}
			participantURIs = append(participantURIs, uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, srcID))
		}

		id, _ := f.table("/data/compact_bounds.data", `{
			"fields": [
				{"name": "Title", "kind": "text", "primary": true},
				{"name": "Body", "kind": "text"},
				{"name": "Participants", "kind": "identity", "config": {"multiple": true}}
			]
		}`)

		bodyChunk := strings.Repeat("a", 20<<10)
		makeRows := func(start, count int) []record {
			rows := make([]record, count)
			for i := range count {
				rows[i] = record{
					"Title":        fmt.Sprintf("Row %02d", start+i),
					"Body":         bodyChunk,
					"Participants": participantURIs,
				}
			}
			return rows
		}
		mustStatus(t, f.batch("", insert(id, makeRows(0, 12)...)), "")

		nonCompact := f.page(id, record{"keys": "name", "limit": 100})
		if len(nonCompact.Items) >= 12 || !nonCompact.Pagination.HasMoreAfter {
			t.Fatalf("expected non-compact to truncate < 12 rows under MaxRowBytes, got %d items hasMoreAfter=%v", len(nonCompact.Items), nonCompact.Pagination.HasMoreAfter)
		}

		compactAll := f.page(id, record{"keys": "name", "compact": true, "limit": 100})
		if len(compactAll.Items) != 12 || compactAll.Pagination.HasMoreAfter {
			t.Fatalf("expected compact:true to fit all 12 rows in 1 page, got %d items hasMoreAfter=%v", len(compactAll.Items), compactAll.Pagination.HasMoreAfter)
		}
		if size, err := successBytes(compactAll); err != nil || size > table.MaxRowBytes {
			t.Fatalf("compact page size %d (err=%v) exceeds MaxRowBytes %d", size, err, table.MaxRowBytes)
		}

		mustStatus(t, f.batch("", insert(id, makeRows(12, 4)...)), "")
		p1 := f.page(id, record{"keys": "name", "compact": true, "limit": 100})
		if len(p1.Items) >= 16 || !p1.Pagination.HasMoreAfter || p1.Pagination.AfterCursor == "" {
			t.Fatalf("expected compact page 1 to trim under MaxRowBytes with cursor, got %d items pagination=%+v", len(p1.Items), p1.Pagination)
		}
		if size, err := successBytes(p1); err != nil || size > table.MaxRowBytes {
			t.Fatalf("compact page 1 size %d (err=%v) exceeds MaxRowBytes %d", size, err, table.MaxRowBytes)
		}
		p2 := f.page(id, record{"keys": "name", "compact": true, "limit": 100, "after": p1.Pagination.AfterCursor})
		if len(p1.Items)+len(p2.Items) != 16 || p2.Pagination.HasMoreAfter {
			t.Fatalf("expected compact page 1 (%d) + page 2 (%d) == 16 with hasMoreAfter=false, got pagination=%+v", len(p1.Items), len(p2.Items), p2.Pagination)
		}
	})
}

func TestHasVisibleTextFiltersInvisibleFillerRunes(t *testing.T) {
	t.Parallel()
	for _, invisible := range []string{
		"",
		"   \t\n",
		"\u3164",
		"\u3164\u3164\u3164",
		"\u2800",
		"\u115f\u1160\uffa0",
		"\u200b\u200c\u200d\u2060\ufeff",
		"\x00\x07\x1f",
		" \u3164\u2800\u200b ",
	} {
		if hasVisibleText(invisible) {
			t.Fatalf("hasVisibleText(%q) = true, want false", invisible)
		}
	}
	for _, visible := range []string{
		"Alice",
		"张三",
		"🚀",
		"\u3164A\u2800",
		"0",
	} {
		if !hasVisibleText(visible) {
			t.Fatalf("hasVisibleText(%q) = false, want true", visible)
		}
	}
}
