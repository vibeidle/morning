package tool

import (
	"encoding/json/v2"
	stderrors "errors"
	"fmt"
	"strings"
	"testing"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestWave1bNonAdminReadOnlyWorkspaceTools(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ch1 := base.NewChannelID()
		ch2 := base.NewChannelID()
		for _, ch := range []base.ChannelID{ch1, ch2} {
			if err := handle.Write().Create(&model.Channel{ID: ch, Name: string(ch), ChannelType: "discord", AccountID: string(ch)}).Error; err != nil {
				t.Fatal(err)
			}
		}
		id1 := "morning://channels/" + string(ch1) + "/contacts/alice"
		id2 := "morning://channels/" + string(ch2) + "/contacts/bob"

		adminPrincipal := auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}
		accounts := &testAccounts{user: adminPrincipal}
		ws := workspace.New(store, nil)
		registry, err := agenttool.NewRegistry(WorkspaceEntries(accounts, ws))
		if err != nil {
			t.Fatal(err)
		}

		execTool := func(t *testing.T, name string, args string) (string, error) {
			t.Helper()
			resolved, err := registry.Resolve(name, name, "", "", nil)
			if err != nil {
				t.Fatalf("resolve %s: %v", name, err)
			}
			ctx := WithAccess(t.Context(), Access{Subject: accounts.user.Subject, Management: false})
			return registry.Execute(ctx, resolved, []byte(args), false, false)
		}

		if _, err := execTool(t, "doc.write", fmt.Sprintf(`{"path":"/data/w1b-note.md","content":"hello %s and %s\n"}`, id1, id2)); err != nil {
			t.Fatalf("seed doc: %v", err)
		}
		if _, err := execTool(t, "table.create", `{"table":"/data/w1b-items.data","fields":[{"name":"Title","kind":"text","primary":true},{"name":"Amount","kind":"number"},{"name":"Owner","kind":"identity"}]}`); err != nil {
			t.Fatalf("seed table: %v", err)
		}
		if _, err := execTool(t, "table.upsert", fmt.Sprintf(`{"table":"/data/w1b-items.data","rows":[{"Title":"Deal1","Amount":100,"Owner":%q},{"Title":"Deal2","Amount":250,"Owner":%q}]}`, id1, id2)); err != nil {
			t.Fatalf("seed rows: %v", err)
		}

		reader := auth.NewAPIKeyPrincipal(auth.APIKeyGrant{
			ID:                 "key_w1b_reader",
			Admin:              false,
			WorkspaceRead:      true,
			ChannelPermissions: []base.ChannelPermission{{ChannelID: string(ch1), ReadOnly: true}},
		})
		accounts.user = *reader

		if out, err := execTool(t, "table.schema", `{"table":"/data/w1b-items.data"}`); err != nil || !strings.Contains(out, "Title") {
			t.Fatalf("reader table.schema failed: out=%s err=%v", out, err)
		}
		qOut, err := execTool(t, "table.query", `{"table":"/data/w1b-items.data"}`)
		if err != nil {
			t.Fatalf("reader table.query failed: %v", err)
		}
		if !strings.Contains(qOut, id1) || strings.Contains(qOut, id2) || !strings.Contains(qOut, "morning://redacted/") {
			t.Fatalf("reader table.query channel redaction failed: %s", qOut)
		}
		aggOut, err := execTool(t, "table.aggregate", `{"table":"/data/w1b-items.data","aggregate":[{"name":"total","op":"sum","field":"Amount"},{"name":"cnt","op":"count"}]}`)
		if err != nil {
			t.Fatalf("reader table.aggregate failed: %v", err)
		}
		var aggPage model.StatsPage
		if err := json.Unmarshal([]byte(aggOut), &aggPage); err != nil || len(aggPage.Items) != 1 || aggPage.Items[0]["total"] != float64(350) {
			t.Fatalf("reader table.aggregate unexpected output: %s err=%v", aggOut, err)
		}
		if _, err := execTool(t, "table.aggregate", `{"table":"/data/w1b-items.data","groupBy":["Owner"],"aggregate":[{"name":"cnt","op":"count"}]}`); !stderrors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("reader table.aggregate groupBy Owner expected ErrPermissionDenied, got %v", err)
		}

		docOut, err := execTool(t, "doc.read", `{"path":"/data/w1b-note.md"}`)
		if err != nil {
			t.Fatalf("reader doc.read failed: %v", err)
		}
		if !strings.Contains(docOut, id1) || strings.Contains(docOut, id2) || !strings.Contains(docOut, "morning://redacted/") {
			t.Fatalf("reader doc.read channel redaction failed: %s", docOut)
		}
		if out, err := execTool(t, "doc.list", `{"path":"/data"}`); err != nil || !strings.Contains(out, "w1b-note") {
			t.Fatalf("reader doc.list failed: out=%s err=%v", out, err)
		}
		if out, err := execTool(t, "doc.search", `{"q":"Deal1","kinds":["row"]}`); err != nil || !strings.Contains(out, "Deal1") {
			t.Fatalf("reader doc.search failed: out=%s err=%v", out, err)
		}

		writeCalls := []struct {
			name string
			args string
		}{
			{"table.upsert", `{"table":"/data/w1b-items.data","rows":[{"Title":"Hack"}]}`},
			{"table.delete", `{"table":"/data/w1b-items.data","filter":{"all":true},"maxRows":1}`},
			{"table.create", `{"table":"/data/w1b-hack.data"}`},
			{"table.column", `{"op":"add","table":"/data/w1b-items.data","field":{"name":"X","kind":"text"}}`},
			{"table.view", `{"op":"create","table":"/data/w1b-items.data","config":{"name":"V2"}}`},
			{"table.batch", `{"items":[{"kind":"insert","table":"/data/w1b-items.data","rows":[{"Title":"Hack"}]}]}`},
			{"doc.write", `{"path":"/data/hack.md","content":"nope"}`},
			{"doc.edit", `{"path":"/data/w1b-note.md","edits":[{"oldText":"hello","newText":"hack"}]}`},
			{"doc.manage", `{"op":"move","path":"/data/w1b-note.md","destination":"/data/moved.md"}`},
		}
		for _, tc := range writeCalls {
			if _, err := execTool(t, tc.name, tc.args); !stderrors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("non-admin %s expected ErrPermissionDenied, got %v", tc.name, err)
			}
		}

		noWS := auth.NewAPIKeyPrincipal(auth.APIKeyGrant{
			ID:            "key_w1b_nows",
			Admin:         false,
			WorkspaceRead: false,
			AllChannels:   true,
		})
		accounts.user = *noWS
		for _, tc := range []struct {
			name string
			args string
		}{
			{"table.schema", `{"table":"/data/w1b-items.data"}`},
			{"table.query", `{"table":"/data/w1b-items.data"}`},
			{"table.aggregate", `{"table":"/data/w1b-items.data","aggregate":[{"name":"cnt","op":"count"}]}`},
			{"doc.read", `{"path":"/data/w1b-note.md"}`},
			{"doc.list", `{"path":"/data"}`},
			{"doc.search", `{"q":"Deal1","kinds":["row"]}`},
		} {
			if _, err := execTool(t, tc.name, tc.args); !stderrors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("non-workspaceRead principal %s expected ErrPermissionDenied, got %v", tc.name, err)
			}
		}
	})
}
