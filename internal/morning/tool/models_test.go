package tool

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"testing"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	aiservice "github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/setting"
	"github.com/vibeidle/morning/pkg/database"
)

func TestModelProviderToolSupportsMagpieAndNewAPI(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		aiSvc := aiservice.New(store, setting.New(store), nil, llm.New(nil, nil))
		accounts := &testAccounts{user: auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}}
		accessCtx := WithAccess(ctx, Access{Subject: accounts.user.Subject, Management: true})

		entries := ModelEntries(accounts, aiSvc)
		byID := map[string]agenttool.Entry{}
		for _, e := range entries {
			byID[e.Definition.ID] = e
		}

		rawPresets, err := byID["model.list"].Execute(accessCtx, agenttool.ResolvedTool{}, jsontext.Value(`{"kind":"presets"}`))
		if err != nil {
			t.Fatalf("model.list presets: %v", err)
		}
		var presets []struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal([]byte(rawPresets), &presets); err != nil {
			t.Fatalf("unmarshal presets: %v", err)
		}
		seen := map[string]bool{}
		for _, p := range presets {
			seen[p.ID] = true
		}
		if !seen["magpie"] || !seen["new-api"] {
			t.Fatalf("presets missing magpie or new-api: %+v", presets)
		}

		rawMagpie, err := byID["model.provider"].Execute(accessCtx, agenttool.ResolvedTool{}, jsontext.Value(`{"op":"create","id":"local-magpie","preset":"magpie","models":[{"modelID":"claude-sonnet-4.5"}]}`))
		if err != nil {
			t.Fatalf("model.provider create magpie: %v", err)
		}
		var magpieView providerView
		if err := json.Unmarshal([]byte(rawMagpie), &magpieView); err != nil {
			t.Fatalf("unmarshal magpie view: %v", err)
		}
		if magpieView.Preset != "magpie" || magpieView.BaseURL != "http://127.0.0.1:3425/v1" {
			t.Fatalf("unexpected magpie provider view: %+v", magpieView)
		}

		rawNewAPI, err := byID["model.provider"].Execute(accessCtx, agenttool.ResolvedTool{}, jsontext.Value(`{"op":"create","id":"relay-newapi","preset":"new-api","baseURL":"https://relay.example.test","models":[{"modelID":"gpt-4o"}]}`))
		if err != nil {
			t.Fatalf("model.provider create new-api: %v", err)
		}
		var newAPIView providerView
		if err := json.Unmarshal([]byte(rawNewAPI), &newAPIView); err != nil {
			t.Fatalf("unmarshal new-api view: %v", err)
		}
		if newAPIView.Preset != "new-api" || newAPIView.BaseURL != "https://relay.example.test/v1" {
			t.Fatalf("unexpected new-api provider view: %+v", newAPIView)
		}
	})
}
