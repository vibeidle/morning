package workspace_test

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
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	"github.com/vibeidle/morning/pkg/database"
)

func TestWaveCWorkspaceMixedRefsRebuildIsolationAndPrecision(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := admin(t)
		s := workspace.New(store, nil)
		s.SetRedactionKey([]byte("wave-c-ws-redaction-key"))

		ch1, err := store.EnsureChannel(t.Context(), "discord", "wc-ch1")
		if err != nil {
			t.Fatal(err)
		}
		chSecret, err := store.EnsureChannel(t.Context(), "discord", "wc-secret")
		if err != nil {
			t.Fatal(err)
		}
		alice := seedIdentity(t, store, ch1.ID, "alice", "Alice")
		bob := seedIdentity(t, store, ch1.ID, "bob", "Bob")
		sessURI := uri.FormatSessionURI(string(ch1.ID), "sess_shared")
		msgURI := uri.FormatMessageURI(string(ch1.ID), "sess_shared", "m100")
		secretMsgURI := uri.FormatMessageURI(string(chSecret.ID), "secret_sess", "m_sec")

		docOnlySess := save(t, s, "/docs/session-only", "Evidence: "+msgURI+"\n")
		docMixed := save(t, s, "/docs/mixed", "Direct [Alice]("+alice.IdentityURI+") and [Sess]("+sessURI+").\n")
		docPlain := save(t, s, "/docs/plain", "Plain note mentioning [Alice]("+alice.IdentityURI+").\n")

		if err := store.WorkspaceRead(t.Context(), func(tx *db.WorkspaceTx) error {
			indexed, err := tx.WorkspaceDocumentIdentityRefURIs(docOnlySess.Node.ID)
			if err != nil {
				return err
			}
			if len(indexed) != 0 {
				t.Fatalf("WorkspaceDocumentIdentityRefURIs must exclude derived session keys, got %v", indexed)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := handle.Write().Create(&model.WorkspaceIdentityRef{
			IdentityURI: sessURI,
			NodeID:      docPlain.Node.ID,
		}).Error; err != nil {
			t.Fatal(err)
		}
		plainRead, err := s.Read(ctx, model.WorkspaceTarget{Path: "/docs/plain"})
		if err != nil {
			t.Fatal(err)
		}
		if plainRead.Refs != nil && len(plainRead.Refs.Sessions) > 0 {
			t.Fatalf("document display refs must NOT feed back derived session search keys from workspace_identity_refs: %+v", plainRead.Refs)
		}
		if err := handle.Write().Delete(&model.WorkspaceIdentityRef{}, "node_id = ? AND identity_uri = ?", docPlain.Node.ID, sessURI).Error; err != nil {
			t.Fatal(err)
		}

		res, err := s.CreateTable(ctx, jsontext.Value(`{
			"path": "/tables/MixedCRM",
			"fields": [
				{"name": "Title", "kind": "text", "primary": true},
				{"name": "Primary", "kind": "identity"},
				{"name": "Secondary", "kind": "identity"},
				{"name": "Sessions", "kind": "session", "config": {"multiple": true}},
				{"name": "Messages", "kind": "message", "config": {"multiple": true}}
			]
		}`), "")
		if err != nil || res.Status != "committed" {
			t.Fatalf("create table: %+v %v", res, err)
		}
		ins, err := s.Insert(ctx, requestJSON(t, "/tables/MixedCRM"), requestJSON(t, map[string]any{
			"rows": []map[string]any{
				{"Title": "Shared Deal", "Primary": alice.IdentityURI, "Secondary": bob.IdentityURI, "Messages": []string{msgURI}},
				{"Title": "Secret Deal ConfidentialAlpha", "Primary": alice.IdentityURI, "Messages": []string{secretMsgURI}},
			},
		}), "")
		if err != nil || ins.Status != "committed" {
			t.Fatalf("insert rows: %+v %v", ins, err)
		}
		row1ID := ins.Items[0].RowID
		row1ETag := ins.Items[0].ETag
		docMixedETag := docMixed.ETag

		if err := handle.Write().Create(&model.WorkspaceIdentityRef{
			IdentityURI: alice.IdentityURI,
			NodeID:      docOnlySess.Node.ID,
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := store.DeleteMigrationMarker(t.Context(), "people_groups_workspace_refs_v1"); err != nil {
			t.Fatal(err)
		}
		if err := store.Migrate(t.Context()); err != nil {
			t.Fatal(err)
		}

		var fakeCount int64
		if err := handle.Read().Model(&model.WorkspaceIdentityRef{}).
			Where("node_id = ? AND identity_uri = ?", docOnlySess.Node.ID, alice.IdentityURI).
			Count(&fakeCount).Error; err != nil || fakeCount != 0 {
			t.Fatalf("offline rebuild failed to clear legacy guessed identity ref: count=%d err=%v", fakeCount, err)
		}
		var sessRefCount int64
		if err := handle.Read().Model(&model.WorkspaceIdentityRef{}).
			Where("node_id = ? AND identity_uri = ?", docOnlySess.Node.ID, sessURI).
			Count(&sessRefCount).Error; err != nil || sessRefCount != 1 {
			t.Fatalf("offline rebuild missing canonical session ref: count=%d err=%v", sessRefCount, err)
		}
		if rc := readIdentityRefCount(t, handle, alice.IdentityURI); rc != 4 {
			t.Fatalf("after offline rebuild alice ref_count = %d, want 4 (mixed doc + plain doc + 2 table rows, excluding session refs)", rc)
		}
		docMixedAfter, err := s.Read(ctx, model.WorkspaceTarget{Path: "/docs/mixed"})
		if err != nil || docMixedAfter.ETag != docMixedETag {
			t.Fatalf("offline rebuild must not alter document ETag: got %q want %q (err=%v)", docMixedAfter.ETag, docMixedETag, err)
		}
		rowAfter, err := s.Exact(ctx, requestJSON(t, "/tables/MixedCRM"), requestJSON(t, map[string]any{"rows": []string{string(row1ID)}}))
		if err != nil || len(rowAfter.Items) != 1 || rowAfter.Items[0].Row.ETag != row1ETag {
			t.Fatalf("offline rebuild must not alter row ETag: got %+v want %q (err=%v)", rowAfter.Items, row1ETag, err)
		}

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
		if err := db.SaveBackupSession(t.Context(), backupHandle, model.Session{ID: "sess_shared", ChannelID: ch1.ID, ContactID: "bob", Name: "Bob"}, now); err != nil {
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

		bobRefs, err := s.IdentityReferences(ctx, bob.IdentityURI, model.Page{Limit: 10})
		if err != nil || len(bobRefs) != 3 {
			t.Fatalf("after session rebind to Bob, Bob should see 3 refs (docOnlySess, docMixed, row1), got %d (%+v) err=%v", len(bobRefs), bobRefs, err)
		}
		aliceRefs, err := s.IdentityReferences(ctx, alice.IdentityURI, model.Page{Limit: 10})
		if err != nil || len(aliceRefs) != 4 {
			t.Fatalf("Alice should retain only direct refs (docMixed + docPlain + 2 rows), got %d (%+v) err=%v", len(aliceRefs), aliceRefs, err)
		}

		largeTargets := make([]string, 0, 210)
		targetToAcc := map[string][]string{
			alice.IdentityURI: {alice.IdentityURI},
			bob.IdentityURI:   {bob.IdentityURI},
			sessURI:           {bob.IdentityURI},
		}
		for i := range 205 {
			dummy := uri.FormatSessionURI(string(ch1.ID), fmt.Sprintf("zzz_dummy_%03d", i))
			largeTargets = append(largeTargets, dummy)
		}
		largeTargets = append(largeTargets, alice.IdentityURI, bob.IdentityURI, sessURI)

		adminPrincipal := &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true}
		items, err := s.QueryIdentityContent(t.Context(), adminPrincipal, largeTargets, targetToAcc, "")
		if err != nil {
			t.Fatal(err)
		}
		var sharedRowItem *model.IdentityContentItem
		for i := range items {
			if items[i].Kind == model.IdentityContentKindTableRow && items[i].RowID == row1ID {
				sharedRowItem = &items[i]
				break
			}
		}
		if sharedRowItem == nil {
			t.Fatalf("second-batch target hit missing from QueryIdentityContent: %+v", items)
		}
		wantVia := []string{alice.IdentityURI, bob.IdentityURI}
		slices.Sort(wantVia)
		if !slices.Equal(sharedRowItem.ViaAccountURIs, wantVia) {
			t.Fatalf("shared row viaAccountURIs = %v, want %v (must preserve both fields without MIN loss)", sharedRowItem.ViaAccountURIs, wantVia)
		}

		noWorkspacePrincipal := &auth.Principal{
			Subject:            "key_no_ws",
			Kind:               auth.APIKey,
			APIKeyID:           "key_no_ws",
			WorkspaceRead:      false,
			ChannelPermissions: []base.ChannelPermission{{ChannelID: string(ch1.ID), ReadOnly: true}},
		}
		noWsItems, err := s.QueryIdentityContent(t.Context(), noWorkspacePrincipal, []string{alice.IdentityURI}, targetToAcc, "")
		if err != nil || len(noWsItems) != 0 {
			t.Fatalf("caller without workspaceRead got %+v err=%v, want empty", noWsItems, err)
		}

		ch1OnlyPrincipal := &auth.Principal{
			Subject:            "key_ch1",
			Kind:               auth.APIKey,
			APIKeyID:           "key_ch1",
			WorkspaceRead:      true,
			ChannelPermissions: []base.ChannelPermission{{ChannelID: string(ch1.ID), ReadOnly: true}},
		}
		secretKeywordItems, err := s.QueryIdentityContent(t.Context(), ch1OnlyPrincipal, []string{alice.IdentityURI}, targetToAcc, "ConfidentialAlpha")
		if err != nil || len(secretKeywordItems) != 0 {
			t.Fatalf("keyword must NOT match redacted unauthorized row text: got %+v err=%v", secretKeywordItems, err)
		}

		tbl, err := s.ReadTable(ctx, requestJSON(t, "/tables/MixedCRM"))
		if err != nil {
			t.Fatal(err)
		}
		_, convReceipt, err := s.EditFields(ctx, requestJSON(t, "/tables/MixedCRM"), requestJSON(t, map[string]any{
			"ifDefinitionETag": tbl.DefinitionETag,
			"ifTableMatch":     tbl.TableETag,
			"force":            true,
			"ops":              []map[string]any{{"op": "convert", "field": "Messages", "to": map[string]any{"kind": "text"}}},
		}), "")
		if err != nil || convReceipt == nil || convReceipt.Status != "committed" {
			t.Fatalf("convert Messages -> text: %+v %v", convReceipt, err)
		}
		var rowSessRefs int64
		if err := handle.Read().Model(&model.WorkspaceIdentityRef{}).
			Where("node_id = ? AND row_id = ? AND identity_uri = ?", res.Items[0].NodeID, row1ID, sessURI).
			Count(&rowSessRefs).Error; err != nil || rowSessRefs != 0 {
			t.Fatalf("converting message field to text must remove its session refs: count=%d err=%v", rowSessRefs, err)
		}
	})
}

func TestWaveCOfflineRebuildPreservesTitledMarkdownTrailingDot(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := admin(t)
		s := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "discord", "wc-m2-dot")
		if err != nil {
			t.Fatal(err)
		}
		plainDot := seedIdentity(t, store, ch.ID, "plain.", "Plain Dot")
		plainNoDot := seedIdentity(t, store, ch.ID, "plain", "Plain No Dot")
		angleDot := seedIdentity(t, store, ch.ID, "angle.", "Angle Dot")
		bareNoDot := seedIdentity(t, store, ch.ID, "bare", "Bare No Dot")
		sessURI := uri.FormatSessionURI(string(ch.ID), "room_m2")

		docContent := fmt.Sprintf(
			"Titled: [Acme](%s \"Title\")\nAngle: [Beta](<%s> 'Single')\nSession: [Room](%s \"Room Title\")\nBare sentence: %s.\n",
			plainDot.IdentityURI,
			angleDot.IdentityURI,
			sessURI,
			bareNoDot.IdentityURI,
		)
		savedDoc := save(t, s, "/docs/m2-titled-links", docContent)

		readSnapshot := func() ([]string, string, string) {
			t.Helper()
			var uris []string
			if err := handle.Read().Model(&model.WorkspaceIdentityRef{}).
				Where("node_id = ?", savedDoc.Node.ID).
				Order("identity_uri ASC").
				Pluck("identity_uri", &uris).Error; err != nil {
				t.Fatal(err)
			}
			view, err := s.Read(ctx, model.WorkspaceTarget{Path: "/docs/m2-titled-links"})
			if err != nil {
				t.Fatal(err)
			}
			return uris, view.Node.Content, view.ETag
		}

		wantURIs := []string{plainDot.IdentityURI, angleDot.IdentityURI, bareNoDot.IdentityURI, sessURI}
		slices.Sort(wantURIs)

		beforeURIs, beforeContent, beforeETag := readSnapshot()
		if !slices.Equal(beforeURIs, wantURIs) {
			t.Fatalf("before rebuild refs = %v, want %v", beforeURIs, wantURIs)
		}
		if rc := readIdentityRefCount(t, handle, plainDot.IdentityURI); rc != 1 {
			t.Fatalf("before rebuild plain. ref_count = %d, want 1", rc)
		}
		if rc := readIdentityRefCount(t, handle, plainNoDot.IdentityURI); rc != 0 {
			t.Fatalf("before rebuild plain (no dot) ref_count = %d, want 0", rc)
		}

		for pass := 1; pass <= 2; pass++ {
			if err := store.DeleteMigrationMarker(t.Context(), "people_groups_workspace_refs_v1"); err != nil {
				t.Fatal(err)
			}
			if err := store.Migrate(t.Context()); err != nil {
				t.Fatal(err)
			}
			afterURIs, afterContent, afterETag := readSnapshot()
			if !slices.Equal(afterURIs, beforeURIs) {
				t.Fatalf("pass %d rebuild refs = %v, want %v", pass, afterURIs, beforeURIs)
			}
			if afterContent != beforeContent || afterETag != beforeETag {
				t.Fatalf("pass %d rebuild mutated content or ETag (etag=%q want %q)", pass, afterETag, beforeETag)
			}
			if rc := readIdentityRefCount(t, handle, plainDot.IdentityURI); rc != 1 {
				t.Fatalf("pass %d plain. ref_count = %d, want 1", pass, rc)
			}
			if rc := readIdentityRefCount(t, handle, plainNoDot.IdentityURI); rc != 0 {
				t.Fatalf("pass %d plain (no dot) ref_count = %d, want 0 (must not truncate trailing dot)", pass, rc)
			}
			if rc := readIdentityRefCount(t, handle, angleDot.IdentityURI); rc != 1 {
				t.Fatalf("pass %d angle. ref_count = %d, want 1", pass, rc)
			}
			if rc := readIdentityRefCount(t, handle, bareNoDot.IdentityURI); rc != 1 {
				t.Fatalf("pass %d bare ref_count = %d, want 1", pass, rc)
			}
		}
	})
}

func TestWaveCOfflineRebuildPreservesMultilineAndBlockquoteRefDefs(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := admin(t)
		s := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "discord", "wc-m2-refdefs")
		if err != nil {
			t.Fatal(err)
		}

		newlineDot := seedIdentity(t, store, ch.ID, "newline.", "Newline Dot")
		newlineNoDot := seedIdentity(t, store, ch.ID, "newline", "Newline No Dot")
		quotedDot := seedIdentity(t, store, ch.ID, "quoted.", "Quoted Dot")
		quotedNoDot := seedIdentity(t, store, ch.ID, "quoted", "Quoted No Dot")
		listedDot := seedIdentity(t, store, ch.ID, "listed.", "Listed Dot")
		listedNoDot := seedIdentity(t, store, ch.ID, "listed", "Listed No Dot")
		emptyDot := seedIdentity(t, store, ch.ID, "empty.", "Empty Dot")
		emptyNoDot := seedIdentity(t, store, ch.ID, "empty", "Empty No Dot")
		bareNoDot := seedIdentity(t, store, ch.ID, "bare", "Bare No Dot")
		encodedSessURI := uri.FormatSessionURI(string(ch.ID), "team/alpha")

		type docSpec struct {
			path    string
			content string
			want    []string
		}
		specs := []docSpec{
			{
				path:    "/docs/m2-newline-ref",
				content: fmt.Sprintf("[Acme][r]\n\n[r]:\n  %s \"Title\"\n", newlineDot.IdentityURI),
				want:    []string{newlineDot.IdentityURI},
			},
			{
				path:    "/docs/m2-quoted-ref",
				content: fmt.Sprintf("[Acme][r]\n\n> [r]: %s \"Title\"\n", quotedDot.IdentityURI),
				want:    []string{quotedDot.IdentityURI},
			},
			{
				path: "/docs/m2-list-and-nested-ref",
				content: fmt.Sprintf(
					"[L][r1] [S][r2] [](%s)\n\n- [r1]: %s \"List Title\"\n\n> [r2]:\n>   %s \"Quoted Session\"\n\nBare %s.\n",
					emptyDot.IdentityURI,
					listedDot.IdentityURI,
					encodedSessURI,
					bareNoDot.IdentityURI,
				),
				want: []string{listedDot.IdentityURI, emptyDot.IdentityURI, encodedSessURI, bareNoDot.IdentityURI},
			},
		}

		type docSnap struct {
			nodeID  base.WorkspaceNodeID
			path    string
			uris    []string
			content string
			etag    string
		}
		snaps := make([]docSnap, 0, len(specs))
		for _, sp := range specs {
			slices.Sort(sp.want)
			saved := save(t, s, sp.path, sp.content)
			var gotURIs []string
			if err := handle.Read().Model(&model.WorkspaceIdentityRef{}).
				Where("node_id = ?", saved.Node.ID).
				Order("identity_uri ASC").
				Pluck("identity_uri", &gotURIs).Error; err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(gotURIs, sp.want) {
				t.Fatalf("before rebuild %s refs = %v, want %v", sp.path, gotURIs, sp.want)
			}
			view, err := s.Read(ctx, model.WorkspaceTarget{Path: sp.path})
			if err != nil {
				t.Fatal(err)
			}
			snaps = append(snaps, docSnap{
				nodeID:  saved.Node.ID,
				path:    sp.path,
				uris:    gotURIs,
				content: view.Node.Content,
				etag:    view.ETag,
			})
		}

		assertRefCounts := func(stage string) {
			t.Helper()
			checks := []struct {
				uri  string
				want int64
			}{
				{newlineDot.IdentityURI, 1},
				{newlineNoDot.IdentityURI, 0},
				{quotedDot.IdentityURI, 1},
				{quotedNoDot.IdentityURI, 0},
				{listedDot.IdentityURI, 1},
				{listedNoDot.IdentityURI, 0},
				{emptyDot.IdentityURI, 1},
				{emptyNoDot.IdentityURI, 0},
				{bareNoDot.IdentityURI, 1},
			}
			for _, chk := range checks {
				if got := readIdentityRefCount(t, handle, chk.uri); got != chk.want {
					t.Fatalf("%s ref_count(%s) = %d, want %d", stage, chk.uri, got, chk.want)
				}
			}
		}

		assertRefCounts("before rebuild")

		for pass := 1; pass <= 2; pass++ {
			if err := store.DeleteMigrationMarker(t.Context(), "people_groups_workspace_refs_v1"); err != nil {
				t.Fatal(err)
			}
			if err := store.Migrate(t.Context()); err != nil {
				t.Fatal(err)
			}
			stage := fmt.Sprintf("pass %d", pass)
			assertRefCounts(stage)
			for _, snap := range snaps {
				var afterURIs []string
				if err := handle.Read().Model(&model.WorkspaceIdentityRef{}).
					Where("node_id = ?", snap.nodeID).
					Order("identity_uri ASC").
					Pluck("identity_uri", &afterURIs).Error; err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(afterURIs, snap.uris) {
					t.Fatalf("%s %s refs = %v, want %v", stage, snap.path, afterURIs, snap.uris)
				}
				view, err := s.Read(ctx, model.WorkspaceTarget{Path: snap.path})
				if err != nil {
					t.Fatal(err)
				}
				if view.Node.Content != snap.content || view.ETag != snap.etag {
					t.Fatalf("%s %s mutated content or ETag (etag=%q want %q)", stage, snap.path, view.ETag, snap.etag)
				}
			}
		}
	})
}
