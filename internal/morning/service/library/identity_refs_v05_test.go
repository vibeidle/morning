package library_test

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/library"
	"github.com/vibeidle/morning/pkg/database"
)

func TestIdentityReferencesSQLGroupedByRowAndSessionLinkMapping(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := admin(t)
		s := library.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "discord", "xref-v05")
		if err != nil {
			t.Fatal(err)
		}
		alice := seedIdentity(t, store, ch.ID, "alice", "Alice")
		if err := store.SaveGroup(t.Context(), model.Group{
			ChannelID: ch.ID,
			ID:        "grp_eng@group",
			Name:      "Engineering",
		}, nil); err != nil {
			t.Fatal(err)
		}
		groupURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindGroup, "grp_eng@group")

		backupCfg := database.DefaultConfig(database.SQLite)
		backupCfg.SQLite.Path = filepath.Join(t.TempDir(), "backup.db")
		backupHandle, err := database.Open(t.Context(), backupCfg, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = backupHandle.Close() })
		if err := db.InitBackup(t.Context(), backupHandle); err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		if err := db.SaveBackupSession(t.Context(), backupHandle, model.Session{ID: "alice", ChannelID: ch.ID, ContactID: "alice", Name: "Alice"}, now); err != nil {
			t.Fatal(err)
		}
		if err := db.SaveBackupSession(t.Context(), backupHandle, model.Session{ID: "grp_eng@group", ChannelID: ch.ID, GroupID: "grp_eng@group", Name: "Engineering"}, now); err != nil {
			t.Fatal(err)
		}
		idxState, err := db.ProbeBackupIndexes(t.Context(), backupHandle)
		if err != nil {
			t.Fatal(err)
		}
		s.SetSessionExpander(func(callCtx context.Context, _ *auth.Principal, accountURIs []string) ([]string, error) {
			var expanded []string
			for _, u := range accountURIs {
				_, ref, err := uri.NormalizeIdentityURI(u)
				if err != nil {
					continue
				}
				sids, _, err := db.BackupSessionIDsForIdentity(callCtx, backupHandle, idxState, base.ChannelID(ref.ChannelID), ref.Kind, ref.SourceID)
				if err != nil {
					return nil, err
				}
				for _, sid := range sids {
					expanded = append(expanded, uri.FormatSessionURI(ref.ChannelID, sid))
				}
			}
			return expanded, nil
		})

		aliceSessURI := uri.FormatSessionURI(string(ch.ID), "alice")
		aliceAnalyze := save(t, s, "/collections/Discord/Alice/ANALYZE", fmt.Sprintf("# Alice\n\nSource: [Alice DM](%s)\n", aliceSessURI))

		groupSessURI := uri.FormatSessionURI(string(ch.ID), "grp_eng@group")
		groupAnalyze := save(t, s, "/collections/Discord/Engineering/ANALYZE", fmt.Sprintf("# Engineering\n\nSource: [Engineering](%s)\n", groupSessURI))

		res, err := s.CreateTable(ctx, jsontext.Value(`{
			"path": "/collections/Discord/Alice/客户反馈",
			"fields": [
				{"name": "Summary", "kind": "text", "primary": true},
				{"name": "Owner", "kind": "identity"},
				{"name": "Members", "kind": "identity", "config": {"multiple": true}},
				{"name": "Message", "kind": "message"}
			]
		}`), "")
		if err != nil || res.Status != "committed" {
			t.Fatalf("create table: %+v %v", res, err)
		}
		msg1 := uri.FormatMessageURI(string(ch.ID), "sess_alice", "m1")
		msg2 := uri.FormatMessageURI(string(ch.ID), "sess_alice", "m2")
		ins, err := s.Insert(ctx, requestJSON(t, "/collections/Discord/Alice/客户反馈"), requestJSON(t, map[string]any{
			"rows": []map[string]any{
				{"Summary": "Issue 1", "Owner": alice.IdentityURI, "Members": []string{alice.IdentityURI}, "Message": msg1},
				{"Summary": "Issue 2", "Owner": alice.IdentityURI, "Message": msg2},
				{"Summary": "Issue 3", "Members": []string{alice.IdentityURI}},
			},
		}), "")
		if err != nil || ins.Status != "committed" {
			t.Fatalf("insert rows: %+v %v", ins, err)
		}

		var collected []model.IdentityReference
		var after string
		for range 10 {
			page, err := s.IdentityReferences(ctx, alice.IdentityURI, model.Page{Limit: 1, After: after})
			if err != nil {
				t.Fatalf("IdentityReferences(after=%q): %v", after, err)
			}
			if len(page) == 0 {
				break
			}
			collected = append(collected, page...)
			last := page[len(page)-1]
			after = model.IdentityRefPosition(last.NodeID, last.FieldID, last.RowID)
		}
		if len(collected) != 4 {
			t.Fatalf("paginated grouped refs = %d (%+v), want 4", len(collected), collected)
		}

		last := collected[len(collected)-1]
		prevPage, err := s.IdentityReferences(ctx, alice.IdentityURI, model.Page{
			Limit:  3,
			Before: model.IdentityRefPosition(last.NodeID, last.FieldID, last.RowID),
		})
		if err != nil || len(prevPage) != 3 || prevPage[0].NodeID != collected[0].NodeID || prevPage[0].RowID != collected[0].RowID {
			t.Fatalf("backward page = %+v, err=%v", prevPage, err)
		}

		byTitle := map[string]model.IdentityReference{}
		for _, item := range collected {
			if item.Kind == "document" {
				byTitle[item.Title] = item
			} else {
				byTitle[item.RowTitle] = item
			}
		}
		if docRef, ok := byTitle["ANALYZE"]; !ok || docRef.NodeID != aliceAnalyze.Node.ID || docRef.Path != "/collections/Discord/Alice/ANALYZE" {
			t.Fatalf("ANALYZE doc ref missing from session URI mapping: %+v", byTitle)
		}
		r1 := byTitle["Issue 1"]
		if !slices.Equal(r1.FieldNames, []string{"Owner", "Members"}) || r1.SourceMessageURI != msg1 {
			t.Fatalf("Issue 1 ref = %+v, want FieldNames=[Owner Members] SourceMessageURI=%q", r1, msg1)
		}
		r2 := byTitle["Issue 2"]
		if !slices.Equal(r2.FieldNames, []string{"Owner"}) || r2.SourceMessageURI != msg2 {
			t.Fatalf("Issue 2 ref = %+v, want FieldNames=[Owner] SourceMessageURI=%q", r2, msg2)
		}
		r3 := byTitle["Issue 3"]
		if !slices.Equal(r3.FieldNames, []string{"Members"}) || r3.SourceMessageURI != "" {
			t.Fatalf("Issue 3 ref = %+v, want FieldNames=[Members] empty SourceMessageURI", r3)
		}

		groupRefs, err := s.IdentityReferences(ctx, groupURI, model.Page{Limit: 10})
		if err != nil || len(groupRefs) != 1 || groupRefs[0].NodeID != groupAnalyze.Node.ID {
			t.Fatalf("group refs from session URI = %+v, err=%v", groupRefs, err)
		}
	})
}

func TestBareMorningEntityURIIndexedInDocumentIdentityRefs(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := admin(t)
		s := library.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "discord", "xref-bare-uri")
		if err != nil {
			t.Fatal(err)
		}
		alice := seedIdentity(t, store, ch.ID, "alice_01", "Alice")
		if err := store.SaveGroup(t.Context(), model.Group{
			ChannelID: ch.ID,
			ID:        "123456@group",
			Name:      "Product Launch Group",
		}, nil); err != nil {
			t.Fatal(err)
		}
		groupCanonical := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindGroup, "123456@group")
		groupRawUnencoded := fmt.Sprintf("morning://channels/%s/groups/123456@group", ch.ID)
		aliceSessURI := uri.FormatSessionURI(string(ch.ID), "alice_01")
		msgURI := uri.FormatMessageURI(string(ch.ID), "123456@group", "msg_1")

		docContent := fmt.Sprintf("%s\n\n# Product Launch Group\n\nPrimary contact: `%s`.\nSession link: %s。\nEvidence: %s\n",
			groupRawUnencoded, alice.IdentityURI, aliceSessURI, msgURI)
		analyzeDoc := save(t, s, "/collections/Discord/ProductLaunch/ANALYZE", docContent)

		groupRefs, err := s.IdentityReferences(ctx, groupCanonical, model.Page{Limit: 10})
		if err != nil {
			t.Fatalf("IdentityReferences(group): %v", err)
		}
		if len(groupRefs) != 1 || groupRefs[0].NodeID != analyzeDoc.Node.ID || groupRefs[0].Kind != "document" {
			t.Fatalf("bare group URI not indexed: got %+v, want ANALYZE node %s", groupRefs, analyzeDoc.Node.ID)
		}

		aliceRefs, err := s.IdentityReferences(ctx, alice.IdentityURI, model.Page{Limit: 10})
		if err != nil {
			t.Fatalf("IdentityReferences(alice): %v", err)
		}
		if len(aliceRefs) != 1 || aliceRefs[0].NodeID != analyzeDoc.Node.ID {
			t.Fatalf("bare contact URI not indexed or duplicated: got %+v, want 1 ref for %s", aliceRefs, analyzeDoc.Node.ID)
		}
	})
}

func TestBareMorningURIChineseQuotesAndMarkdownTrailingDotExactRef(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := admin(t)
		s := library.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "discord", "xref-m4-boundary")
		if err != nil {
			t.Fatal(err)
		}
		aliceDot := seedIdentity(t, store, ch.ID, "alice.", "Alice Dot")
		alicePlain := seedIdentity(t, store, ch.ID, "alice", "Alice Plain")
		if err := store.SaveGroup(t.Context(), model.Group{
			ChannelID: ch.ID,
			ID:        "grp_quote@group",
			Name:      "Quoted Group",
		}, nil); err != nil {
			t.Fatal(err)
		}
		groupCanonical := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindGroup, "grp_quote@group")
		groupRaw := fmt.Sprintf("morning://channels/%s/groups/grp_quote@group", ch.ID)

		docContent := fmt.Sprintf("目标群为“%s”，重点联系人：[成员](%s)。\n", groupRaw, aliceDot.IdentityURI)
		doc := save(t, s, "/collections/Discord/QuotedGroup/ANALYZE", docContent)

		groupRefs, err := s.IdentityReferences(ctx, groupCanonical, model.Page{Limit: 10})
		if err != nil {
			t.Fatalf("IdentityReferences(group): %v", err)
		}
		if len(groupRefs) != 1 || groupRefs[0].NodeID != doc.Node.ID {
			t.Fatalf("bare group URI inside Chinese quotes not indexed: got %+v, want 1 ref for %s", groupRefs, doc.Node.ID)
		}

		aliceDotRefs, err := s.IdentityReferences(ctx, aliceDot.IdentityURI, model.Page{Limit: 10})
		if err != nil {
			t.Fatalf("IdentityReferences(alice.): %v", err)
		}
		if len(aliceDotRefs) != 1 || aliceDotRefs[0].NodeID != doc.Node.ID {
			t.Fatalf("markdown contact link ending with dot missing exact ref: got %+v", aliceDotRefs)
		}

		alicePlainRefs, err := s.IdentityReferences(ctx, alicePlain.IdentityURI, model.Page{Limit: 10})
		if err != nil {
			t.Fatalf("IdentityReferences(alice): %v", err)
		}
		if len(alicePlainRefs) != 0 {
			t.Fatalf("markdown contact link ending with dot must not create spurious trimmed ref for alice: got %+v", alicePlainRefs)
		}
	})
}

func TestIdentityReferencesAmpersandContactAllSyntaxes(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := admin(t)
		s := library.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "discord", "fixture-r1")
		if err != nil {
			t.Fatal(err)
		}
		target := seedIdentity(t, store, ch.ID, "a&b", "A and B")
		decoy := seedIdentity(t, store, ch.ID, "a&amp;b", "Literal Entity")

		rawURI := fmt.Sprintf("morning://channels/%s/contacts/a&b", ch.ID)
		encodedURI := fmt.Sprintf("morning://channels/%s/contacts/a%%26b", ch.ID)

		save(t, s, "/amp-1.md", "<"+rawURI+">")
		save(t, s, "/amp-2.md", "[label]("+rawURI+")")
		save(t, s, "/amp-3.md", "[label][k]\n\n[k]: "+rawURI+"\n")
		save(t, s, "/amp-4.md", "<"+encodedURI+">")

		gotTarget, err := s.IdentityReferences(ctx, target.IdentityURI, model.Page{Limit: 10})
		if err != nil {
			t.Fatalf("IdentityReferences(a&b): %v", err)
		}
		gotDecoy, err := s.IdentityReferences(ctx, decoy.IdentityURI, model.Page{Limit: 10})
		if err != nil {
			t.Fatalf("IdentityReferences(a&amp;b): %v", err)
		}
		if len(gotTarget) != 4 || len(gotDecoy) != 0 {
			t.Fatalf("IdentityReferences counts = (%d, %d), want (4, 0)", len(gotTarget), len(gotDecoy))
		}
	})
}
