package workspace_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type spySearchCatalog struct {
	searchDocsCalls atomic.Int64
	pluginKeyCalls  atomic.Int64
	docs            []model.SearchObject
	pluginKeys      []string
}

func (c *spySearchCatalog) SearchDocuments(ctx context.Context) ([]model.SearchObject, error) {
	c.searchDocsCalls.Add(1)
	if p := auth.FromContext(ctx); p == nil || !p.IsAdmin() {
		return nil, errors.ErrPermissionDenied
	}
	return c.docs, nil
}

func (c *spySearchCatalog) PluginSearchKeys(ctx context.Context) ([]string, error) {
	c.pluginKeyCalls.Add(1)
	if p := auth.FromContext(ctx); p == nil || !p.IsAdmin() {
		return nil, errors.ErrPermissionDenied
	}
	return c.pluginKeys, nil
}

func TestWorkspaceReadScopeMatrixAndHMACRedaction(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		adminCtx := admin(t)

		ch1, err := store.EnsureChannel(ctx, "discord", "w1c-ch1")
		if err != nil {
			t.Fatal(err)
		}
		ch2, err := store.EnsureChannel(ctx, "discord", "w1c-ch2")
		if err != nil {
			t.Fatal(err)
		}
		id1 := seedIdentity(t, store, ch1.ID, "alice_1", "Alice Visible")
		id2 := seedIdentity(t, store, ch2.ID, "bob_2", "Bob Secret")
		if _, err := store.UpsertIdentityNote(ctx, id2.IdentityURI, "底价50万 仅管理员可见备注", model.IdentityNoteSourceHuman); err != nil {
			t.Fatal(err)
		}
		ch1Msg := uri.FormatMessageURI(string(ch1.ID), "room_vis", "msg_vis")
		ch2Msg := uri.FormatMessageURI(string(ch2.ID), "room_secret", "msg_secret")
		ch1Sess := uri.FormatSessionURI(string(ch1.ID), "room_vis")
		ch2Sess := uri.FormatSessionURI(string(ch2.ID), "room_secret")

		catFields, err := sqltype.EncodeJSON(map[string]string{"name": "secret.catalog", "description": "sharedkeyword catalog entry"})
		if err != nil {
			t.Fatal(err)
		}
		catSpy := &spySearchCatalog{
			docs: []model.SearchObject{{
				Key:       "catalog:secret.catalog",
				Kind:      "catalog",
				Title:     "secret.catalog",
				Reference: "secret.catalog",
				Fields:    catFields,
			}},
			pluginKeys: []string{"plugin:demo:1.0.0/README.md"},
		}
		pluginFields, err := sqltype.EncodeJSON(map[string]string{"body": "sharedkeyword plugin doc"})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.WorkspaceWrite(ctx, func(w *db.WorkspaceTx) error {
			return w.PutSearchObject(model.SearchObject{
				Key:       "plugin:demo:1.0.0/README.md",
				Kind:      "plugin",
				Title:     "Demo Plugin",
				Reference: model.PluginDocumentReference("demo", "README.md"),
				Fields:    pluginFields,
			})
		}); err != nil {
			t.Fatal(err)
		}

		s := workspace.New(store, catSpy)
		s.SetRedactionKey([]byte("test-hmac-redaction-key-32-bytes"))

		docWrite, err := s.WriteFile(adminCtx, model.WorkspaceFileWrite{
			RequestID:   rid(),
			Path:        "/data/brief.md",
			IfNoneMatch: "*",
			Content: "sharedkeyword document referencing [Alice](" + id1.IdentityURI + "), [Bob](" + id2.IdentityURI + "), " +
				"[VisMsg](" + ch1Msg + "), [SecretMsg](" + ch2Msg + "), [VisSess](" + ch1Sess + "), and [SecretSess](" + ch2Sess + ").\n",
		})
		if err != nil || docWrite.Status != "committed" {
			t.Fatalf("write brief.md: %+v %v", docWrite, err)
		}
		receiptID := docWrite.RequestID

		tablePath := "/data/Deals.data"
		tblCreate, err := s.CreateTable(adminCtx, jsontext.Value(fmt.Sprintf(`{
			"path": %q,
			"name": "Deals sharedkeyword",
			"fields": [
				{"name": "Title", "kind": "text", "primary": true, "description": "Deals sharedkeyword"},
				{"name": "Owner", "kind": "identity"},
				{"name": "Participants", "kind": "identity", "config": {"multiple": true}},
				{"name": "Msg", "kind": "message"},
				{"name": "Msgs", "kind": "message", "config": {"multiple": true}},
				{"name": "Sess", "kind": "session"},
				{"name": "Sesses", "kind": "session", "config": {"multiple": true}}
			],
			"fullText": ["Title"]
		}`, tablePath)), "")
		if err != nil || tblCreate.Status != "committed" {
			t.Fatalf("create table: %+v %v", tblCreate, err)
		}
		tblDef, err := s.ReadTable(adminCtx, requestJSON(t, tablePath))
		if err != nil {
			t.Fatal(err)
		}
		var ownerFID, participantsFID, msgFID, msgsFID, sessFID, sessesFID base.WorkspaceFieldID
		for _, f := range tblDef.Fields {
			switch f.Name {
			case "Owner":
				ownerFID = f.ID
			case "Participants":
				participantsFID = f.ID
			case "Msg":
				msgFID = f.ID
			case "Msgs":
				msgsFID = f.ID
			case "Sess":
				sessFID = f.ID
			case "Sesses":
				sessesFID = f.ID
			}
		}

		insRes, err := s.Insert(adminCtx, requestJSON(t, tablePath), requestJSON(t, map[string]any{
			"rows": []map[string]any{
				{
					"Title":        "Deal sharedkeyword",
					"Owner":        id2.IdentityURI,
					"Participants": []string{id1.IdentityURI, id2.IdentityURI},
					"Msg":          ch2Msg,
					"Msgs":         []string{ch1Msg, ch2Msg},
					"Sess":         ch2Sess,
					"Sesses":       []string{ch1Sess, ch2Sess},
				},
			},
		}), "")
		if err != nil || insRes.Status != "committed" {
			t.Fatalf("insert row: %+v %v", insRes, err)
		}
		rowID := insRes.Items[0].RowID
		rowETag := insRes.Items[0].ETag

		wsReaderPrincipal := auth.NewAPIKeyPrincipal(auth.APIKeyGrant{
			ID:                 "key_ws_ch1",
			WorkspaceRead:      true,
			ChannelPermissions: []base.ChannelPermission{{ChannelID: string(ch1.ID), ReadOnly: true}},
		})
		wsReaderCtx := auth.WithPrincipal(ctx, wsReaderPrincipal)
		noWsPrincipal := auth.NewAPIKeyPrincipal(auth.APIKeyGrant{
			ID:          "key_no_ws",
			AllChannels: true,
		})
		noWsCtx := auth.WithPrincipal(ctx, noWsPrincipal)
		linkCtx := auth.WithPrincipal(ctx, &auth.Principal{
			Kind:          auth.InstanceLink,
			Subject:       "link_peer",
			Admin:         true,
			WorkspaceRead: true,
			AllChannels:   true,
		})

		adminSearch, err := s.Search(adminCtx, model.ContentSearch{Query: "sharedkeyword"})
		if err != nil {
			t.Fatalf("admin search: %v", err)
		}
		adminKinds := map[string]bool{}
		for _, item := range adminSearch.Items {
			adminKinds[item.Kind] = true
		}
		for _, wantKind := range []string{"document", "row", "table", "catalog", "plugin"} {
			if !adminKinds[wantKind] {
				t.Fatalf("admin search missing kind %q: got %+v", wantKind, adminSearch.Items)
			}
		}

		catSpy.searchDocsCalls.Store(0)
		catSpy.pluginKeyCalls.Store(0)

		readerSearch, err := s.Search(wsReaderCtx, model.ContentSearch{Query: "sharedkeyword"})
		if err != nil {
			t.Fatalf("workspace reader search: %v", err)
		}
		if catSpy.searchDocsCalls.Load() != 0 || catSpy.pluginKeyCalls.Load() != 0 {
			t.Fatalf("non-admin search invoked catalog: searchDocs=%d pluginKeys=%d", catSpy.searchDocsCalls.Load(), catSpy.pluginKeyCalls.Load())
		}
		readerKinds := []string{}
		for _, item := range readerSearch.Items {
			readerKinds = append(readerKinds, item.Kind)
		}
		slices.Sort(readerKinds)
		if !slices.Equal(readerKinds, []string{"document", "row", "table"}) {
			t.Fatalf("workspace reader search kinds = %v, want [document row table]", readerKinds)
		}

		readerSearchRaw, err := json.Marshal(readerSearch)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"bob_2", string(ch2.ID), "room_secret", "msg_secret", id2.IdentityURI, ch2Msg, ch2Sess} {
			if strings.Contains(string(readerSearchRaw), secret) {
				t.Fatalf("workspace reader search leaked ch2 secret %q: %s", secret, readerSearchRaw)
			}
		}
		if !strings.Contains(string(readerSearchRaw), "morning://redacted/") || !strings.Contains(string(readerSearchRaw), id1.IdentityURI) {
			t.Fatalf("workspace reader search missing expected redaction or ch1 URI: %s", readerSearchRaw)
		}
		for _, secretQuery := range []string{"bob_2", string(ch2.ID), "room_secret", "msg_secret"} {
			probeSearch, err := s.Search(wsReaderCtx, model.ContentSearch{Query: secretQuery})
			if err != nil {
				t.Fatalf("workspace reader probe search(%q): %v", secretQuery, err)
			}
			if len(probeSearch.Items) != 0 {
				t.Fatalf("workspace reader probe search(%q) leaked items: %+v", secretQuery, probeSearch.Items)
			}
		}
		adminProbe, err := s.Search(adminCtx, model.ContentSearch{Query: "bob_2"})
		if err != nil || len(adminProbe.Items) != 1 {
			t.Fatalf("admin search(bob_2) regression: %+v %v", adminProbe, err)
		}
		catSpy.searchDocsCalls.Store(0)
		catSpy.pluginKeyCalls.Store(0)

		noteSearch, err := s.Search(wsReaderCtx, model.ContentSearch{Query: "底价50万"})
		if err != nil || len(noteSearch.Items) != 0 {
			t.Fatalf("identity admin note leaked into search: items=%+v err=%v", noteSearch.Items, err)
		}

		for _, forbiddenKinds := range [][]string{{"catalog"}, {"plugin"}, {"document", "catalog"}} {
			if _, err := s.Search(wsReaderCtx, model.ContentSearch{Query: "sharedkeyword", Kinds: forbiddenKinds}); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("non-admin search kinds=%v got err=%v, want ErrPermissionDenied", forbiddenKinds, err)
			}
		}
		if _, err := s.Search(wsReaderCtx, model.ContentSearch{Query: "sharedkeyword", Kinds: []string{"setting"}}); err == nil || errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("removed setting kind should fail as invalid_field, got err=%v", err)
		}
		if catSpy.searchDocsCalls.Load() != 0 || catSpy.pluginKeyCalls.Load() != 0 {
			t.Fatalf("forbidden non-admin search invoked catalog: searchDocs=%d pluginKeys=%d", catSpy.searchDocsCalls.Load(), catSpy.pluginKeyCalls.Load())
		}

		readView, err := s.Read(wsReaderCtx, model.WorkspaceTarget{Path: "/data/brief.md"})
		if err != nil {
			t.Fatalf("reader Read: %v", err)
		}
		readViewRaw, err := json.Marshal(readView)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"bob_2", string(ch2.ID), "room_secret", "msg_secret", id2.IdentityURI, ch2Msg, ch2Sess} {
			if strings.Contains(string(readViewRaw), secret) {
				t.Fatalf("reader Read leaked ch2 secret %q: %s", secret, readViewRaw)
			}
		}
		if !strings.Contains(readView.Node.Content, "morning://redacted/") || !strings.Contains(readView.Node.Content, id1.IdentityURI) {
			t.Fatalf("reader Read content missing redaction/ch1 URI: %s", readView.Node.Content)
		}
		listedViews, err := s.List(wsReaderCtx, model.WorkspaceTarget{Path: "/data"}, "", 10)
		if err != nil {
			t.Fatalf("reader List: %v", err)
		}
		listedRaw, err := json.Marshal(listedViews)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"bob_2", string(ch2.ID), "room_secret", "msg_secret"} {
			if strings.Contains(string(listedRaw), secret) {
				t.Fatalf("reader List leaked ch2 secret %q: %s", secret, listedRaw)
			}
		}
		if _, err := s.FindNodes(wsReaderCtx, "brief", 10); err != nil {
			t.Fatalf("reader FindNodes: %v", err)
		}
		if _, err := s.ReadTable(wsReaderCtx, requestJSON(t, tablePath)); err != nil {
			t.Fatalf("reader ReadTable: %v", err)
		}
		if _, err := s.ListViews(wsReaderCtx, requestJSON(t, tablePath)); err != nil {
			t.Fatalf("reader ListViews: %v", err)
		}
		if _, err := s.ReadView(wsReaderCtx, requestJSON(t, tablePath), tblDef.DefaultView.View.ID); err != nil {
			t.Fatalf("reader ReadView: %v", err)
		}
		if _, err := s.TableSchema(wsReaderCtx, requestJSON(t, tablePath), jsontext.Value(`{}`)); err != nil {
			t.Fatalf("reader TableSchema: %v", err)
		}
		if _, err := s.Stats(wsReaderCtx, requestJSON(t, tablePath), jsontext.Value(`{"aggregate":[{"name":"n","op":"count"}]}`)); err != nil {
			t.Fatalf("reader Stats: %v", err)
		}

		for _, fieldName := range []string{"Owner", "Msg", "Sess"} {
			if _, err := s.Stats(wsReaderCtx, requestJSON(t, tablePath), requestJSON(t, map[string]any{
				"aggregate": []map[string]any{{"name": "n", "op": "count"}},
				"groupBy":   []string{fieldName},
			})); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("reader Stats groupBy %s err = %v, want ErrPermissionDenied", fieldName, err)
			}
			if _, err := s.Rows(wsReaderCtx, requestJSON(t, tablePath), requestJSON(t, map[string]any{
				"sort":  []map[string]any{{"field": fieldName, "desc": true}},
				"limit": 1,
			})); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("reader Rows sort %s err = %v, want ErrPermissionDenied", fieldName, err)
			}
		}

		fakeCh2ID := uri.FormatIdentityURI(string(ch2.ID), model.IdentityKindContact, "nonexistent_bob")
		unknownChID := uri.FormatIdentityURI(string(base.NewChannelID()), model.IdentityKindContact, "nonexistent_ch")
		fakeCh2Msg := uri.FormatMessageURI(string(ch2.ID), "room_fake", "msg_fake")
		fakeCh2Sess := uri.FormatSessionURI(string(ch2.ID), "room_fake")

		for _, tc := range []struct {
			name   string
			filter map[string]any
		}{
			{"owner-eq-real-ch2", map[string]any{"field": "Owner", "op": "eq", "value": id2.IdentityURI}},
			{"owner-eq-fake-ch2", map[string]any{"field": "Owner", "op": "eq", "value": fakeCh2ID}},
			{"owner-eq-unknown-ch", map[string]any{"field": "Owner", "op": "eq", "value": unknownChID}},
			{"owner-in-real-ch2", map[string]any{"field": "Owner", "op": "in", "values": []string{id2.IdentityURI}}},
			{"owner-in-fake-ch2", map[string]any{"field": "Owner", "op": "in", "values": []string{fakeCh2ID}}},
			{"participants-hasAny-real-ch2", map[string]any{"field": "Participants", "op": "hasAny", "values": []string{id2.IdentityURI}}},
			{"participants-hasAny-fake-ch2", map[string]any{"field": "Participants", "op": "hasAny", "values": []string{fakeCh2ID}}},
			{"participants-hasAll-real-ch2", map[string]any{"field": "Participants", "op": "hasAll", "values": []string{id1.IdentityURI, id2.IdentityURI}}},
			{"participants-hasAll-fake-ch2", map[string]any{"field": "Participants", "op": "hasAll", "values": []string{id1.IdentityURI, fakeCh2ID}}},
			{"msg-eq-real-ch2", map[string]any{"field": "Msg", "op": "eq", "value": ch2Msg}},
			{"msg-eq-fake-ch2", map[string]any{"field": "Msg", "op": "eq", "value": fakeCh2Msg}},
			{"sess-eq-real-ch2", map[string]any{"field": "Sess", "op": "eq", "value": ch2Sess}},
			{"sess-eq-fake-ch2", map[string]any{"field": "Sess", "op": "eq", "value": fakeCh2Sess}},
		} {
			page, err := s.Rows(wsReaderCtx, requestJSON(t, tablePath), requestJSON(t, map[string]any{"filter": tc.filter}))
			if err != nil {
				t.Fatalf("reader filter %s unexpected error: %v", tc.name, err)
			}
			if len(page.Items) != 0 {
				t.Fatalf("reader filter %s leaked existence oracle: got %d items, want 0", tc.name, len(page.Items))
			}
			statsPage, err := s.Stats(wsReaderCtx, requestJSON(t, tablePath), requestJSON(t, map[string]any{
				"aggregate": []map[string]any{{"name": "n", "op": "count"}},
				"filter":    tc.filter,
			}))
			if err != nil || len(statsPage.Items) != 1 || statsPage.Items[0]["n"] != float64(0) {
				t.Fatalf("reader stats filter %s leaked existence oracle: %+v err=%v", tc.name, statsPage.Items, err)
			}
		}

		allowedFilterPage, err := s.Rows(wsReaderCtx, requestJSON(t, tablePath), requestJSON(t, map[string]any{
			"filter": map[string]any{"field": "Participants", "op": "hasAny", "values": []string{id1.IdentityURI}},
		}))
		if err != nil || len(allowedFilterPage.Items) != 1 {
			t.Fatalf("reader authorized channel filter regression: %+v err=%v", allowedFilterPage.Items, err)
		}

		adminGroupStats, err := s.Stats(adminCtx, requestJSON(t, tablePath), requestJSON(t, map[string]any{
			"aggregate": []map[string]any{{"name": "n", "op": "count"}},
			"groupBy":   []string{"Owner"},
		}))
		if err != nil || len(adminGroupStats.Items) != 1 {
			t.Fatalf("admin Stats groupBy Owner regression: %+v err=%v", adminGroupStats.Items, err)
		}

		isRedactedURI := func(u string) bool {
			if !strings.HasPrefix(u, "morning://redacted/") {
				return false
			}
			hexPart := strings.TrimPrefix(u, "morning://redacted/")
			return len(hexPart) == 16
		}

		checkRedactedRow := func(label string, item model.TableRowValue, refs *model.WorkspaceRefs) {
			t.Helper()
			rawJSON, err := json.Marshal(struct {
				Item model.TableRowValue  `json:"item"`
				Refs *model.WorkspaceRefs `json:"refs,omitempty"`
			}{Item: item, Refs: refs})
			if err != nil {
				t.Fatal(err)
			}
			rawStr := string(rawJSON)
			if strings.Contains(rawStr, `"display"`) {
				t.Fatalf("%s must not contain display field: %s", label, rawStr)
			}
			for _, secret := range []string{"Bob Secret", "bob_2", string(ch2.ID), "room_secret", "msg_secret"} {
				if strings.Contains(rawStr, secret) {
					t.Fatalf("%s leaked ch2 secret %q in payload: %s", label, secret, rawStr)
				}
			}

			var ownerVal string
			if err := json.Unmarshal(item.Values[string(ownerFID)], &ownerVal); err != nil || !isRedactedURI(ownerVal) {
				t.Fatalf("%s Owner value = %s, want morning://redacted/{16-hex}", label, item.Values[string(ownerFID)])
			}
			if refs == nil {
				t.Fatalf("%s expected refs for ch1", label)
			}
			if _, leaked := refs.Identities[id2.IdentityURI]; leaked {
				t.Fatalf("%s leaked ch2 identity into refs: %+v", label, refs.Identities)
			}
			if _, leaked := refs.Identities[ownerVal]; leaked {
				t.Fatalf("%s redacted URI must not appear in refs.identities: %+v", label, refs.Identities)
			}

			var partVals []string
			if err := json.Unmarshal(item.Values[string(participantsFID)], &partVals); err != nil || len(partVals) != 2 || partVals[0] != id1.IdentityURI || partVals[1] != ownerVal {
				t.Fatalf("%s Participants values = %v, want [%s, %s]", label, partVals, id1.IdentityURI, ownerVal)
			}
			p1, ok1 := refs.Identities[id1.IdentityURI]
			if !ok1 || p1.Name != "Alice Visible" || p1.ChannelID != ch1.ID || p1.SourceID != "alice_1" || p1.Kind != "contact" {
				t.Fatalf("%s ch1 participant ref = %+v (ok=%v), want full summary", label, p1, ok1)
			}

			var msgVal string
			if err := json.Unmarshal(item.Values[string(msgFID)], &msgVal); err != nil || !isRedactedURI(msgVal) {
				t.Fatalf("%s Msg value = %s, want redacted placeholder", label, item.Values[string(msgFID)])
			}
			var msgsVals []string
			if err := json.Unmarshal(item.Values[string(msgsFID)], &msgsVals); err != nil || len(msgsVals) != 2 || msgsVals[0] != ch1Msg || msgsVals[1] != msgVal {
				t.Fatalf("%s Msgs values = %v, want [%s, %s]", label, msgsVals, ch1Msg, msgVal)
			}

			var sessVal string
			if err := json.Unmarshal(item.Values[string(sessFID)], &sessVal); err != nil || !isRedactedURI(sessVal) {
				t.Fatalf("%s Sess value = %s, want redacted placeholder", label, item.Values[string(sessFID)])
			}
			var sessesVals []string
			if err := json.Unmarshal(item.Values[string(sessesFID)], &sessesVals); err != nil || len(sessesVals) != 2 || sessesVals[0] != ch1Sess || sessesVals[1] != sessVal {
				t.Fatalf("%s Sesses values = %v, want [%s, %s]", label, sessesVals, ch1Sess, sessVal)
			}
			if _, leaked := refs.Sessions[ch2Sess]; leaked {
				t.Fatalf("%s leaked ch2 session into refs: %+v", label, refs.Sessions)
			}
		}

		rowsPage, err := s.Rows(wsReaderCtx, requestJSON(t, tablePath), jsontext.Value(`{"limit":10}`))
		if err != nil || len(rowsPage.Items) != 1 {
			t.Fatalf("reader Rows: %+v %v", rowsPage, err)
		}
		checkRedactedRow("Rows", rowsPage.Items[0], rowsPage.Refs)

		exactRes, err := s.Exact(wsReaderCtx, requestJSON(t, tablePath), requestJSON(t, map[string]any{"rows": []string{string(rowID)}}))
		if err != nil || len(exactRes.Items) != 1 || exactRes.Items[0].Row == nil {
			t.Fatalf("reader Exact: %+v %v", exactRes, err)
		}
		checkRedactedRow("Exact", *exactRes.Items[0].Row, exactRes.Refs)

		for _, tc := range []struct {
			name string
			fid  base.WorkspaceFieldID
		}{
			{"Owner", ownerFID},
			{"Msg", msgFID},
			{"Sess", sessFID},
		} {
			cellRes, err := s.Exact(wsReaderCtx, requestJSON(t, tablePath), requestJSON(t, map[string]any{
				"rows":     []string{string(rowID)},
				"fields":   []string{string(tc.fid)},
				"cellOnly": true,
			}))
			if err != nil || len(cellRes.Items) != 1 || cellRes.Items[0].Row == nil || cellRes.Refs != nil {
				t.Fatalf("reader Exact(cellOnly, %s): %+v %v", tc.name, cellRes, err)
			}
			var cellVal string
			if err := json.Unmarshal(cellRes.Items[0].Row.Values[string(tc.fid)], &cellVal); err != nil || !isRedactedURI(cellVal) {
				t.Fatalf("reader Exact(cellOnly, %s) value = %s, want morning://redacted/{16-hex}", tc.name, cellRes.Items[0].Row.Values[string(tc.fid)])
			}
		}

		parentPath := "/data/ParentDeals.data"
		parentCreate, err := s.CreateTable(adminCtx, jsontext.Value(fmt.Sprintf(`{
			"path": %q,
			"name": "ParentDeals",
			"fields": [
				{"name": "Name", "kind": "text", "primary": true},
				{"name": "Deal", "kind": "relation", "config": {"table": %q}}
			]
		}`, parentPath, tblDef.ID)), "")
		if err != nil || parentCreate.Status != "committed" {
			t.Fatalf("create parent table: %+v %v", parentCreate, err)
		}
		parentDef, err := s.ReadTable(adminCtx, requestJSON(t, parentPath))
		if err != nil {
			t.Fatal(err)
		}
		var dealRelFID base.WorkspaceFieldID
		for _, f := range parentDef.Fields {
			if f.Name == "Deal" {
				dealRelFID = f.ID
			}
		}
		if r, err := s.Insert(adminCtx, requestJSON(t, parentPath), requestJSON(t, map[string]any{
			"rows": []map[string]any{{"Name": "Parent 1", "Deal": string(rowID)}},
		}), ""); err != nil || r.Status != "committed" {
			t.Fatalf("insert parent row: %+v %v", r, err)
		}
		expandedPage, err := s.Rows(wsReaderCtx, requestJSON(t, parentPath), requestJSON(t, map[string]any{
			"expand": []map[string]any{{"field": "Deal", "fields": []string{"Owner", "Participants", "Msg", "Sess"}}},
		}))
		if err != nil || len(expandedPage.Items) != 1 {
			t.Fatalf("reader expanded Rows: %+v %v", expandedPage, err)
		}
		rawExpanded := string(expandedPage.Items[0].Expanded[string(dealRelFID)])
		if rawExpanded == "" {
			t.Fatalf("missing expanded relation payload")
		}
		rawExpandedFull, _ := json.Marshal(expandedPage)
		for _, secret := range []string{"Bob Secret", "bob_2", string(ch2.ID), "room_secret", "msg_secret"} {
			if strings.Contains(string(rawExpandedFull), secret) {
				t.Fatalf("expanded relation leaked ch2 secret %q: %s", secret, rawExpandedFull)
			}
		}
		if !strings.Contains(rawExpanded, "morning://redacted/") || expandedPage.Refs == nil || expandedPage.Refs.Identities[id1.IdentityURI].Name != "Alice Visible" {
			t.Fatalf("expanded relation missing expected redaction/ch1 refs: expanded=%s refs=%+v", rawExpanded, expandedPage.Refs)
		}

		adminRows, err := s.Rows(adminCtx, requestJSON(t, tablePath), jsontext.Value(`{"limit":10}`))
		if err != nil || len(adminRows.Items) != 1 || adminRows.Refs == nil {
			t.Fatalf("admin Rows: %+v %v", adminRows, err)
		}
		adminOwner, ok := adminRows.Refs.Identities[id2.IdentityURI]
		if !ok || adminOwner.Name != "Bob Secret" || adminOwner.ChannelID != ch2.ID {
			t.Fatalf("admin unredacted owner ref regression: %+v (ok=%v)", adminOwner, ok)
		}

		ch1Refs, err := s.IdentityReferences(wsReaderCtx, id1.IdentityURI, model.Page{Limit: 10})
		if err != nil || len(ch1Refs) != 2 {
			t.Fatalf("reader ch1 IdentityReferences = %+v, err=%v", ch1Refs, err)
		}
		if _, err := s.IdentityReferences(wsReaderCtx, id2.IdentityURI, model.Page{Limit: 10}); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("reader ch2 IdentityReferences err = %v, want ErrNotFound", err)
		}
		if _, err := s.IdentityReferences(wsReaderCtx, uri.FormatIdentityURI(string(base.NewChannelID()), model.IdentityKindContact, "missing"), model.Page{Limit: 10}); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("reader nonexistent IdentityReferences err = %v, want ErrNotFound", err)
		}

		if _, err := s.WriteFile(wsReaderCtx, model.WorkspaceFileWrite{RequestID: rid(), Path: "/data/nope.md", IfNoneMatch: "*", Content: "nope"}); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("reader WriteFile err = %v, want ErrPermissionDenied", err)
		}
		if _, err := s.EditDocument(wsReaderCtx, model.WorkspaceDocumentEdit{RequestID: rid(), Path: "/data/brief.md", Edits: []model.WorkspaceTextEdit{{OldText: "sharedkeyword", NewText: "hacked"}}}); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("reader EditDocument err = %v, want ErrPermissionDenied", err)
		}
		if _, err := s.ApplyPatch(wsReaderCtx, "*** Begin Patch\n*** Request ID: "+rid()+"\n*** Add File: /data/p.md\n+hi\n*** End Patch\n"); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("reader ApplyPatch err = %v, want ErrPermissionDenied", err)
		}
		if _, err := s.Move(wsReaderCtx, model.WorkspaceMove{RequestID: rid(), Path: "/data/brief.md", Destination: "/data/moved.md"}); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("reader Move err = %v, want ErrPermissionDenied", err)
		}
		if _, _, err := s.DeleteSubtree(wsReaderCtx, model.WorkspaceSubtreeDelete{NodeID: tblDef.ID, ExpectedPath: "/data", Preview: true}, ""); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("reader DeleteSubtree err = %v, want ErrPermissionDenied", err)
		}
		if _, err := s.CreateTable(wsReaderCtx, jsontext.Value(`{"path":"/data/nope.data","fields":[{"name":"Name","kind":"text"}]}`), ""); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("reader CreateTable err = %v, want ErrPermissionDenied", err)
		}
		if _, err := s.Insert(wsReaderCtx, requestJSON(t, tablePath), jsontext.Value(`{"rows":[{"Title":"x"}]}`), ""); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("reader Insert err = %v, want ErrPermissionDenied", err)
		}
		if _, err := s.Update(wsReaderCtx, requestJSON(t, tablePath), requestJSON(t, map[string]any{"updates": []map[string]any{{"row": string(rowID), "set": map[string]any{"Title": "x"}}}}), ""); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("reader Update err = %v, want ErrPermissionDenied", err)
		}
		if _, err := s.Delete(wsReaderCtx, requestJSON(t, tablePath), requestJSON(t, map[string]any{"rows": []map[string]any{{"row": string(rowID), "etag": rowETag}}}), ""); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("reader Delete err = %v, want ErrPermissionDenied", err)
		}
		if _, err := s.ApplyBatch(wsReaderCtx, jsontext.Value(`{"items":[{"kind":"check","table":"/data/Deals.data"}]}`), ""); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("reader ApplyBatch err = %v, want ErrPermissionDenied", err)
		}
		if _, _, err := s.EditFields(wsReaderCtx, requestJSON(t, tablePath), requestJSON(t, map[string]any{"ifDefinitionETag": tblDef.DefinitionETag, "preview": true, "ops": []map[string]any{{"op": "dropTable"}}}), ""); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("reader EditFields err = %v, want ErrPermissionDenied", err)
		}
		if _, err := s.CreateView(wsReaderCtx, requestJSON(t, tablePath), jsontext.Value(`{"name":"v2"}`), ""); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("reader CreateView err = %v, want ErrPermissionDenied", err)
		}
		if _, err := s.Receipt(wsReaderCtx, receiptID); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("reader Receipt err = %v, want ErrPermissionDenied", err)
		}

		for name, deniedCtx := range map[string]context.Context{"no_workspace_read": noWsCtx, "instance_link": linkCtx} {
			if _, err := s.Search(deniedCtx, model.ContentSearch{Query: "sharedkeyword"}); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("%s Search err = %v, want ErrPermissionDenied", name, err)
			}
			if _, err := s.Search(deniedCtx, model.ContentSearch{Query: "sharedkeyword", Table: &model.WorkspaceTarget{Path: tablePath}}); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("%s table Search err = %v, want ErrPermissionDenied", name, err)
			}
			if _, err := s.Read(deniedCtx, model.WorkspaceTarget{Path: "/data/brief.md"}); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("%s Read err = %v, want ErrPermissionDenied", name, err)
			}
			if _, err := s.List(deniedCtx, model.WorkspaceTarget{Path: "/data"}, "", 10); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("%s List err = %v, want ErrPermissionDenied", name, err)
			}
			if _, err := s.FindNodes(deniedCtx, "brief", 10); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("%s FindNodes err = %v, want ErrPermissionDenied", name, err)
			}
			if _, err := s.ReadTable(deniedCtx, requestJSON(t, tablePath)); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("%s ReadTable err = %v, want ErrPermissionDenied", name, err)
			}
			if _, err := s.Rows(deniedCtx, requestJSON(t, tablePath), jsontext.Value(`{"limit":10}`)); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("%s Rows err = %v, want ErrPermissionDenied", name, err)
			}
			if _, err := s.Exact(deniedCtx, requestJSON(t, tablePath), requestJSON(t, map[string]any{"rows": []string{string(rowID)}})); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("%s Exact err = %v, want ErrPermissionDenied", name, err)
			}
			if _, err := s.Stats(deniedCtx, requestJSON(t, tablePath), jsontext.Value(`{"aggregate":[{"name":"n","op":"count"}]}`)); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("%s Stats err = %v, want ErrPermissionDenied", name, err)
			}
			if _, err := s.IdentityReferences(deniedCtx, id1.IdentityURI, model.Page{Limit: 10}); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("%s IdentityReferences err = %v, want ErrPermissionDenied", name, err)
			}
		}
	})
}
