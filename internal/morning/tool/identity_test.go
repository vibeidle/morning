package tool

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"testing"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/pkg/database"
)

func TestChannelReferencesAtAgentBoundary(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		channels, err := channelservice.New(2, channelservice.ToolConfig{Timeout: time.Second}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := channels.Close(); err != nil {
				t.Error(err)
			}
		})
		row, err := store.EnsureChannel(t.Context(), "a", "bob")
		if err != nil {
			t.Fatal(err)
		}
		accounts := WithChannelResolver(&testAccounts{user: auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin}}, channels)
		ctx := WithAccess(t.Context(), Access{Management: true, Subject: auth.LocalAdmin})
		var update agenttool.Entry
		for _, item := range ChannelEntries(accounts, channels, &Late[LocalAgents]{}) {
			if item.Definition.ID == "channel.manage" {
				update = item
			}
		}
		output, err := update.Execute(ctx, agenttool.ResolvedTool{}, jsontext.Value(`{"op":"update","channelID":"bob","name":"alice","alias":"bj","comment":"owner note"}`))
		if err != nil {
			t.Fatal(err)
		}
		var got channelOutput
		if err := json.Unmarshal([]byte(output), &got); err != nil || got.ID != row.ID || got.Name != "alice" || got.Alias != "bj" || got.Comment != "owner note" {
			t.Fatalf("update output %s %v", output, err)
		}
		// Typed nested Channel fields and the string-valued outbox target share the same boundary.
		type parameters struct {
			Rules  []model.SessionRules `json:"rules"`
			Target struct {
				ChannelID string `json:"channelID"`
			} `json:"target"`
			Arguments jsontext.Value `json:"arguments"`
		}
		echo := entry(accounts, managementTool("reference_fixture", "system", "fixture", "fixture", true, `{"type":"object"}`), func(_ context.Context, _ Access, in parameters) (any, error) { return in, nil })
		output, err = echo.Execute(ctx, agenttool.ResolvedTool{}, jsontext.Value(`{"rules":[{"channelID":"bj"}],"target":{"channelID":"alice"},"arguments":{"channelID":"native/source"}}`))
		var nested parameters
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(output), &nested); err != nil || len(nested.Rules) != 1 || nested.Rules[0].ChannelID != row.ID || nested.Target.ChannelID != string(row.ID) || string(nested.Arguments) != `{"channelID":"native/source"}` {
			t.Fatalf("nested output %s %v", output, err)
		}
		if base.ChannelID(got.ID).Validate() != nil {
			t.Fatal("tool returned non-ID")
		}
	})
}
