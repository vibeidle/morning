package channel

import (
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/pkg/database"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestReferencePriorityAndAmbiguity(t *testing.T) {
	t.Parallel()
	x := model.Channel{ID: base.NewChannelID(), Name: "alice", Alias: "bj"}
	y := model.Channel{ID: base.NewChannelID(), Name: "bj", Alias: string(x.ID)}
	for _, ref := range []string{string(x.ID), "bj", "alice"} {
		row, err := matchChannel(ref, []model.Channel{y, x})
		if err != nil || row.ID != x.ID {
			t.Fatalf("%s = %+v, %v", ref, row, err)
		}
	}
	if _, err := matchChannel("missing", []model.Channel{x, y}); !errors.Is(err, errors.ErrNotFound) {
		t.Fatal(err)
	}
	for _, alias := range []bool{false, true} {
		duplicate := model.Channel{ID: base.NewChannelID(), Name: x.Name}
		ref := x.Name
		if alias {
			duplicate.Alias = x.Alias
			ref = x.Alias
		}
		_, err := matchChannel(ref, []model.Channel{x, duplicate})
		if !errors.Is(err, errors.ErrConflict) || !strings.Contains(errors.Describe(err).Detail, string(x.ID)) || !strings.Contains(errors.Describe(err).Detail, string(duplicate.ID)) {
			t.Fatalf("ambiguity = %v", err)
		}
	}
}

func TestReferenceDiagnosticsPreserveVisibility(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		morning, err := store.EnsureMorning(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		a, err := store.EnsureChannel(t.Context(), "fixture", "allowed")
		if err != nil {
			t.Fatal(err)
		}
		b, err := store.EnsureChannel(t.Context(), "fixture", "hidden")
		if err != nil {
			t.Fatal(err)
		}
		a, err = store.UpdateChannelNames(t.Context(), a.ID, model.ChannelChanges{Name: new("Allowed owner"), Alias: new("allowed-alias")})
		if err != nil {
			t.Fatal(err)
		}
		b, err = store.UpdateChannelNames(t.Context(), b.ID, model.ChannelChanges{Name: new("Hidden owner")})
		if err != nil {
			t.Fatal(err)
		}
		manager := &Service{store: store, tools: map[base.ChannelID]toolCache{}}
		principal := &auth.Principal{Kind: auth.APIKey, Subject: "scoped", APIKeyID: "scoped", ChannelPermissions: []base.ChannelPermission{{ChannelID: string(a.ID), ReadOnly: true}}}
		manager.tools[a.ID] = toolCache{items: []cachedTool{{spec: channelclient.ToolSpec{Name: "custom.read", ReadOnly: true}}}}
		var diagnostics []string
		for _, ref := range []string{"unknown-reference", string(b.ID)} {
			_, err := manager.ResolveChannel(t.Context(), ref, principal)
			report := errors.Describe(err)
			if report.Kind != errors.NotFound || !strings.Contains(report.Detail, ref) || !strings.Contains(report.Detail, "channel.list") || strings.Contains(report.Detail, b.Name) {
				t.Fatalf("unsafe or unactionable diagnostic: %+v", report)
			}
			diagnostics = append(diagnostics, strings.ReplaceAll(report.Detail, ref, "<submitted-reference>"))
		}
		if diagnostics[0] != diagnostics[1] {
			t.Fatalf("hidden existence distinguishable: %v", diagnostics)
		}
		for _, ref := range []string{a.Alias, string(morning.ID) + "/" + a.Alias, morning.Name + "/" + string(a.ID)} {
			row, err := manager.ResolveChannel(t.Context(), ref, principal)
			if err != nil || row.ID != a.ID {
				t.Fatalf("valid reference %q no longer resolves: %+v %v", ref, row, err)
			}
		}
		longRef := strings.Repeat("x", 2048) + "private-tail"
		_, err = manager.ResolveChannel(t.Context(), longRef, principal)
		if detail := errors.Describe(err).Detail; !strings.Contains(detail, strings.Repeat("x", 128)) || strings.Contains(detail, "private-tail") || len(detail) > 400 {
			t.Fatalf("unbounded diagnostic: %s", detail)
		}
		c := model.Channel{ID: base.NewChannelID(), MorningID: base.NewMorningID(), ChannelType: "fixture", AccountID: "remote", Name: a.Name}
		if err := store.SaveRemoteChannels(t.Context(), []model.RemoteChannel{{Channel: c, MorningName: morning.Name}}); err != nil {
			t.Fatal(err)
		}
		if err := store.SetChannelEnablement(t.Context(), c.ID, model.ChannelEnablementEnabled); err != nil {
			t.Fatal(err)
		}
		_, err = manager.ResolveChannel(t.Context(), morning.Name+"/"+a.Alias, principal)
		if detail := errors.Describe(err).Detail; !errors.Is(err, errors.ErrConflict) || strings.Contains(detail, string(c.MorningID)) || strings.Contains(detail, string(morning.ID)) {
			t.Fatalf("restricted instance ambiguity: %v", err)
		}
		principal.ChannelPermissions = append(principal.ChannelPermissions, base.ChannelPermission{ChannelID: string(c.ID), ReadOnly: true})
		manager.tools[c.ID] = toolCache{items: []cachedTool{{spec: channelclient.ToolSpec{Name: "custom.read", ReadOnly: true}}}}
		_, err = manager.ResolveChannel(t.Context(), a.Name, principal)
		if detail := errors.Describe(err).Detail; !errors.Is(err, errors.ErrConflict) || !strings.Contains(detail, string(a.ID)) || !strings.Contains(detail, string(c.ID)) || strings.Contains(detail, string(b.ID)) {
			t.Fatalf("ambiguity changed or leaked: %v", err)
		}
	})
}
