package workspace_test

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	"github.com/vibeidle/morning/pkg/database"
)

func seedIdentity(t *testing.T, store *db.Store, chID base.ChannelID, contactID, name string) model.IdentityDetails {
	t.Helper()
	if err := store.SaveContact(t.Context(), model.Contact{
		ChannelID: chID,
		ID:        contactID,
		Name:      name,
		AvatarURL: "https://example.invalid/" + contactID + ".png",
	}); err != nil {
		t.Fatal(err)
	}
	idURI := uri.FormatIdentityURI(string(chID), model.IdentityKindContact, contactID)
	details, err := store.Identity(t.Context(), idURI)
	if err != nil {
		t.Fatal(err)
	}
	return details
}

func countWorkspaceRelations(t *testing.T, handle *database.Handle) int64 {
	t.Helper()
	var n int64
	if err := handle.Read().Model(&model.WorkspaceRelation{}).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

func TestACW1a1MultiIdentityNormalizeFilterLongURIAndChannelGuards(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := admin(t)
		s := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "test", "w1a-identity")
		if err != nil {
			t.Fatal(err)
		}
		agentCh, err := store.EnsureChannel(t.Context(), "claude-code", "w1a-agent")
		if err != nil {
			t.Fatal(err)
		}
		id1 := seedIdentity(t, store, ch.ID, "org/u1", "Alice")
		id2 := seedIdentity(t, store, ch.ID, "u2", "Bob")
		longSourceID := "long_" + strings.Repeat("a", 240)
		longURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, longSourceID)
		unknownURI := uri.FormatIdentityURI(string(base.NewChannelID()), model.IdentityKindContact, "ghost")
		agentURI := uri.FormatIdentityURI(string(agentCh.ID), model.IdentityKindContact, "subagent")

		const tablePath = "/data/People.data"
		createBody := jsontext.Value(fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Name", "kind": "text", "primary": true},
				{"name": "Primary", "kind": "identity"},
				{"name": "Accounts", "kind": "identity", "config": {"multiple": true}}
			]
		}`, tablePath))
		res, err := s.CreateTable(ctx, createBody, "")
		if err != nil || res.Status != "committed" {
			t.Fatalf("create table: %+v %v", res, err)
		}
		tbl, err := s.ReadTable(ctx, requestJSON(t, tablePath))
		if err != nil {
			t.Fatal(err)
		}
		var primaryFID, accountsFID base.WorkspaceFieldID
		for _, f := range tbl.Fields {
			switch f.Name {
			case "Primary":
				primaryFID = f.ID
			case "Accounts":
				accountsFID = f.ID
			}
		}

		variant1 := strings.ReplaceAll(id1.IdentityURI, "%2F", "%2f")
		insertBody := requestJSON(t, map[string]any{
			"rows": []map[string]any{
				{
					"Name":     "Alice Merged",
					"Primary":  variant1,
					"Accounts": []string{variant1, id2.IdentityURI},
				},
				{
					"Name":     "Bob Solo",
					"Primary":  id2.IdentityURI,
					"Accounts": []string{id2.IdentityURI},
				},
				{
					"Name":     "Long URI",
					"Primary":  longURI,
					"Accounts": []string{longURI},
				},
			},
		})
		insRes, err := s.Insert(ctx, requestJSON(t, tablePath), insertBody, "")
		if err != nil || insRes.Status != "committed" {
			t.Fatalf("insert rows: %+v %v", insRes, err)
		}
		row1ID, row2ID, row3ID := insRes.Items[0].RowID, insRes.Items[1].RowID, insRes.Items[2].RowID

		exact, err := s.Exact(ctx, requestJSON(t, tablePath), requestJSON(t, map[string]any{"rows": []string{string(row1ID)}}))
		if err != nil || len(exact.Items) != 1 || exact.Items[0].Row == nil {
			t.Fatalf("exact row1: %+v %v", exact, err)
		}
		row1 := exact.Items[0].Row
		var gotPrimary string
		if err := json.Unmarshal(row1.Values[string(primaryFID)], &gotPrimary); err != nil || gotPrimary != id1.IdentityURI {
			t.Fatalf("stored Primary = %s (%v), want %q", row1.Values[string(primaryFID)], err, id1.IdentityURI)
		}
		var gotAccounts []string
		if err := json.Unmarshal(row1.Values[string(accountsFID)], &gotAccounts); err != nil || !slices.Equal(gotAccounts, []string{id1.IdentityURI, id2.IdentityURI}) {
			t.Fatalf("stored Accounts = %s (%v)", row1.Values[string(accountsFID)], err)
		}
		if exact.Refs == nil {
			t.Fatalf("expected refs on exact result")
		}
		id1Ref, ok := exact.Refs.Identities[id1.IdentityURI]
		if !ok || id1Ref.Kind != "contact" || id1Ref.ChannelID != ch.ID || id1Ref.SourceID != "org/u1" || id1Ref.Name != "Alice" {
			t.Fatalf("Primary identity ref = %+v (ok=%v)", id1Ref, ok)
		}

		pageAny, err := s.Rows(ctx, requestJSON(t, tablePath), requestJSON(t, map[string]any{
			"filter": map[string]any{"field": "Accounts", "op": "hasAny", "values": []string{id2.IdentityURI}},
		}))
		if err != nil || len(pageAny.Items) != 2 {
			t.Fatalf("hasAny id2: %+v %v", pageAny, err)
		}
		pageAll, err := s.Rows(ctx, requestJSON(t, tablePath), requestJSON(t, map[string]any{
			"filter": map[string]any{"field": "Accounts", "op": "hasAll", "values": []string{variant1, id2.IdentityURI}},
		}))
		if err != nil || len(pageAll.Items) != 1 || pageAll.Items[0].RowID != row1ID {
			t.Fatalf("hasAll [id1, id2]: %+v %v", pageAll, err)
		}
		pageEq, err := s.Rows(ctx, requestJSON(t, tablePath), requestJSON(t, map[string]any{
			"filter": map[string]any{"field": "Primary", "op": "eq", "value": id2.IdentityURI},
		}))
		if err != nil || len(pageEq.Items) != 1 || pageEq.Items[0].RowID != row2ID {
			t.Fatalf("eq id2: %+v %v", pageEq, err)
		}
		pageLong, err := s.Rows(ctx, requestJSON(t, tablePath), requestJSON(t, map[string]any{
			"filter": map[string]any{"field": "Primary", "op": "eq", "value": longURI},
		}))
		if err != nil || len(pageLong.Items) != 1 || pageLong.Items[0].RowID != row3ID {
			t.Fatalf("eq longURI: %+v %v", pageLong, err)
		}

		badRes, err := s.Insert(ctx, requestJSON(t, tablePath), requestJSON(t, map[string]any{
			"rows": []map[string]any{{"Name": "Ghost", "Primary": unknownURI}},
		}), "")
		if err != nil {
			t.Fatalf("insert unknown channel unexpected error: %v", err)
		}
		if badRes.Status != "failed" || badRes.Error == nil || badRes.Error.Code != "not_found" {
			t.Fatalf("want failed not_found receipt for unknown channel, got %+v", badRes)
		}

		agentRes, err := s.Insert(ctx, requestJSON(t, tablePath), requestJSON(t, map[string]any{
			"rows": []map[string]any{{"Name": "Agent", "Primary": agentURI}},
		}), "")
		if err != nil {
			t.Fatalf("insert local agent channel unexpected error: %v", err)
		}
		if agentRes.Status != "failed" || agentRes.Error == nil || agentRes.Error.Code != "not_found" {
			t.Fatalf("want failed not_found receipt for local coding agent channel, got %+v", agentRes)
		}

		if _, err := s.Rows(ctx, requestJSON(t, tablePath), requestJSON(t, map[string]any{"expand": []string{"Primary"}})); err == nil {
			t.Fatal("expand accepted identity field")
		}

		if n := countWorkspaceRelations(t, handle); n != 0 {
			t.Fatalf("workspace_relations count = %d, want 0", n)
		}
	})
}

func TestACW1a2WeakMessageAndSessionRefsOfflineNormalizedAndNoRelations(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := admin(t)
		s := workspace.New(store, nil)

		const tablePath = "/data/Evidence.data"
		res, err := s.CreateTable(ctx, jsontext.Value(fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Title", "kind": "text", "primary": true},
				{"name": "Message", "kind": "message"},
				{"name": "Messages", "kind": "message", "config": {"multiple": true}},
				{"name": "Session", "kind": "session"},
				{"name": "Sessions", "kind": "session", "config": {"multiple": true}}
			]
		}`, tablePath)), "")
		if err != nil || res.Status != "committed" {
			t.Fatalf("create table: %+v %v", res, err)
		}

		chID := "ch_offline_test"
		canonicalMsg := uri.FormatMessageURI(chID, "room:1@group", "msg:42@group")
		unencodedMsg := "morning://channels/" + chID + "/sessions/room:1@group/messages/msg:42@group"
		canonicalSess := uri.FormatSessionURI(chID, "room:1@group")
		unencodedSess := "morning://channels/" + chID + "/sessions/room:1@group"

		ins, err := s.Insert(ctx, requestJSON(t, tablePath), requestJSON(t, map[string]any{
			"rows": []map[string]any{
				{
					"Title":    "Evidence 1",
					"Message":  canonicalMsg,
					"Messages": []string{canonicalMsg},
					"Session":  canonicalSess,
					"Sessions": []string{canonicalSess},
				},
			},
		}), "")
		if err != nil || ins.Status != "committed" {
			t.Fatalf("insert offline weak refs: %+v %v", ins, err)
		}
		rowID := ins.Items[0].RowID

		for name, filter := range map[string]map[string]any{
			"message-eq":     {"field": "Message", "op": "eq", "value": unencodedMsg},
			"message-hasAny": {"field": "Messages", "op": "hasAny", "values": []string{unencodedMsg}},
			"session-eq":     {"field": "Session", "op": "eq", "value": unencodedSess},
			"session-hasAny": {"field": "Sessions", "op": "hasAny", "values": []string{unencodedSess}},
		} {
			page, err := s.Rows(ctx, requestJSON(t, tablePath), requestJSON(t, map[string]any{"filter": filter}))
			if err != nil || len(page.Items) != 1 || page.Items[0].RowID != rowID {
				t.Fatalf("%s filter failed: items=%+v err=%v", name, page.Items, err)
			}
		}

		for name, row := range map[string]map[string]any{
			"bad-message": {"Title": "Bad", "Message": "morning://channels/ch/sessions/s"},
			"bad-session": {"Title": "Bad", "Session": "morning://channels/ch/sessions/s/messages/m"},
		} {
			bad, err := s.Insert(ctx, requestJSON(t, tablePath), requestJSON(t, map[string]any{"rows": []map[string]any{row}}), "")
			if err != nil {
				t.Fatalf("%s unexpected error: %v", name, err)
			}
			if bad.Status != "failed" || bad.Error == nil || bad.Error.Code != "invalid_reference" {
				t.Fatalf("%s want invalid_reference, got %+v", name, bad)
			}
		}

		if n := countWorkspaceRelations(t, handle); n != 0 {
			t.Fatalf("workspace_relations count = %d, want 0", n)
		}
	})
}
