package tool

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"testing"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/apikey"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func findEntry(t *testing.T, entries []agenttool.Entry, id string) agenttool.Entry {
	t.Helper()
	for _, e := range entries {
		if e.Definition.ID == id {
			return e
		}
	}
	t.Fatalf("entry %q not found", id)
	return agenttool.Entry{}
}

func TestAPIKeyManageLibraryReadAndValidation(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		keys := apikey.New(store)
		t.Cleanup(func() {
			if err := keys.Shutdown(context.Background()); err != nil {
				t.Error(err)
			}
		})
		accounts := &testAccounts{user: auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}}
		entries := APIKeyEntries(accounts, keys)
		manage := findEntry(t, entries, "apikey.manage")
		list := findEntry(t, entries, "apikey.list")

		ctx := WithAccess(t.Context(), Access{Subject: auth.LocalAdmin, Management: true})

		createdRaw, err := manage.Execute(ctx, agenttool.ResolvedTool{}, jsontext.Value(`{"op":"create","name":"library-reader","libraryRead":true}`))
		if err != nil {
			t.Fatalf("apikey.manage create libraryRead=true: %v", err)
		}
		var created struct {
			ID          base.APIKeyID `json:"id"`
			LibraryRead bool          `json:"libraryRead"`
		}
		if err := json.Unmarshal([]byte(createdRaw), &created); err != nil {
			t.Fatalf("unmarshal create response %s: %v", createdRaw, err)
		}
		if !created.LibraryRead {
			t.Fatalf("create response missing libraryRead=true: %s", createdRaw)
		}
		stored, err := keys.Get(t.Context(), created.ID)
		if err != nil || !stored.LibraryRead {
			t.Fatalf("stored key libraryRead=%v err=%v", stored, err)
		}

		readRaw, err := list.Execute(ctx, agenttool.ResolvedTool{}, jsontext.Value(`{"keyID":"`+string(created.ID)+`"}`))
		if err != nil {
			t.Fatalf("apikey.list keyID: %v", err)
		}
		var readBack struct {
			LibraryRead bool `json:"libraryRead"`
		}
		if err := json.Unmarshal([]byte(readRaw), &readBack); err != nil {
			t.Fatalf("unmarshal list response %s: %v", readRaw, err)
		}
		if !readBack.LibraryRead {
			t.Fatalf("apikey.list did not return libraryRead=true: %s", readRaw)
		}

		updatedRaw, err := manage.Execute(ctx, agenttool.ResolvedTool{}, jsontext.Value(`{"op":"update","keyID":"`+string(created.ID)+`","libraryRead":false}`))
		if err != nil {
			t.Fatalf("apikey.manage update libraryRead=false: %v", err)
		}
		var updated struct {
			LibraryRead bool `json:"libraryRead"`
		}
		if err := json.Unmarshal([]byte(updatedRaw), &updated); err != nil {
			t.Fatalf("unmarshal update response %s: %v", updatedRaw, err)
		}
		if updated.LibraryRead {
			t.Fatalf("update response kept libraryRead=true: %s", updatedRaw)
		}
		stored, err = keys.Get(t.Context(), created.ID)
		if err != nil || stored.LibraryRead {
			t.Fatalf("stored key did not clear libraryRead: %+v %v", stored, err)
		}

		updatedRaw, err = manage.Execute(ctx, agenttool.ResolvedTool{}, jsontext.Value(`{"op":"update","keyID":"`+string(created.ID)+`","libraryRead":true}`))
		if err != nil {
			t.Fatalf("apikey.manage update libraryRead=true: %v", err)
		}
		if err := json.Unmarshal([]byte(updatedRaw), &updated); err != nil || !updated.LibraryRead {
			t.Fatalf("re-enabling libraryRead failed: %s %v", updatedRaw, err)
		}

		if _, err := manage.Execute(ctx, agenttool.ResolvedTool{}, jsontext.Value(`{"op":"create","name":"bad-admin","admin":true,"libraryRead":true}`)); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("admin + libraryRead err = %v, want ErrInvalidArgument", err)
		}

		if strings.Contains(list.Definition.Description, "expiry") {
			t.Fatalf("apikey.list description still mentions expiry: %q", list.Definition.Description)
		}
		if strings.Contains(string(manage.Definition.InputSchema), "expiredAt") {
			t.Fatalf("apikey.manage schema still contains expiredAt: %s", manage.Definition.InputSchema)
		}
		if !strings.Contains(string(manage.Definition.InputSchema), `"status":{"type":"integer","enum":[1,2]}`) {
			t.Fatalf("apikey.manage status schema missing enum [1,2]: %s", manage.Definition.InputSchema)
		}
		for _, payload := range []string{
			`{"op":"create","name":"bad0","status":0}`,
			`{"op":"create","name":"bad4","status":4}`,
			`{"op":"update","keyID":"` + string(created.ID) + `","status":5}`,
		} {
			if _, err := manage.Execute(ctx, agenttool.ResolvedTool{}, jsontext.Value(payload)); err == nil {
				t.Fatalf("apikey.manage %s succeeded, want error", payload)
			}
		}

		if len(model.ChatTools) != len(model.DirectTools) {
			t.Fatalf("ChatTools (%v) and DirectTools (%v) diverged", model.ChatTools, model.DirectTools)
		}
	})
}

func TestChatToolDescriptionsUseAssistantTerminology(t *testing.T) {
	t.Parallel()
	entries := ChatEntries(nil, nil)
	for _, id := range []string{"chat.list", "chat.session", "chat.config"} {
		e := findEntry(t, entries, id)
		if strings.Contains(e.Definition.Name, "built-in Chat") || strings.Contains(e.Definition.Description, "built-in Chat") {
			t.Errorf("%s still mentions \"built-in Chat\": name=%q desc=%q", id, e.Definition.Name, e.Definition.Description)
		}
		if !strings.Contains(e.Definition.Name, "Assistant") || !strings.Contains(e.Definition.Description, "Assistant") {
			t.Errorf("%s should use \"Assistant\" terminology: name=%q desc=%q", id, e.Definition.Name, e.Definition.Description)
		}
	}
}
