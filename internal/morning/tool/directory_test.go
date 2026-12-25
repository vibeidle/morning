package tool

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"testing"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	entityservice "github.com/vibeidle/morning/internal/morning/service/entity"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type senderMessages struct {
	channel model.Channel
	message model.Message
	err     error
}

func (s *senderMessages) GetChannel(context.Context, string) (model.Channel, error) {
	return s.channel, nil
}
func (s *senderMessages) GetMessage(context.Context, base.ChannelID, string, string) (model.Message, error) {
	return s.message, s.err
}
func (s *senderMessages) ListMessages(context.Context, base.ChannelID, model.MessageQuery) (model.MessagePage, error) {
	return model.MessagePage{}, errors.ErrInvalidArgument
}

// entryByID returns the registered entry with the given tool ID.
func entryByID(t *testing.T, entries []agenttool.Entry, id string) agenttool.Entry {
	t.Helper()
	for _, item := range entries {
		if item.Definition.ID == id {
			return item
		}
	}
	t.Fatalf("tool %s is not registered", id)
	return agenttool.Entry{}
}

func TestDirectorySearchAndIdentityToolsAuthorization(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		if _, err := store.EnsureMorning(ctx); err != nil {
			t.Fatal(err)
		}
		ch, err := store.EnsureChannel(ctx, "discord", "tool-dir-ch")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: ch.ID, ID: "u1", DisplayName: "Alice", SortName: "alice"}); err != nil {
			t.Fatal(err)
		}
		aliceURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "u1")
		if _, err := store.UpsertIdentityNote(ctx, aliceURI, "VIP note", model.IdentityNoteSourceHuman); err != nil {
			t.Fatal(err)
		}
		remoteChID := base.NewChannelID()
		if err := store.SaveRemoteChannels(ctx, []model.RemoteChannel{{
			MorningName: "Peer",
			Channel: model.Channel{
				ID:          remoteChID,
				MorningID:   base.NewMorningID(),
				ChannelType: "discord",
				AccountID:   "remote-1",
				Name:        "Peer Discord",
			},
		}}); err != nil {
			t.Fatal(err)
		}
		if err := store.SetChannelEnablement(ctx, remoteChID, model.ChannelEnablementEnabled); err != nil {
			t.Fatal(err)
		}

		accounts := &testAccounts{user: auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true}}
		svc := entityservice.New(store)
		entries := EntityEntries(accounts, svc)
		op := entryByID(t, entries, "directory.search")
		getOp := entryByID(t, entries, "identity.get")
		annotateOp := entryByID(t, entries, "identity.annotate")

		if !op.Definition.ManagementOnly || !op.Definition.ReadOnly {
			t.Fatalf("directory.search flags: ManagementOnly=%v ReadOnly=%v", op.Definition.ManagementOnly, op.Definition.ReadOnly)
		}

		nonMgmtCtx := WithAccess(ctx, Access{Subject: auth.LocalAdmin, Management: false})
		if _, err := op.Execute(nonMgmtCtx, agenttool.ResolvedTool{}, jsontext.Value(`{}`)); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("non-management execution got %v, want PermissionDenied", err)
		}

		accounts.user = auth.Principal{Subject: "key_1", Kind: auth.APIKey, APIKeyID: "key_1", ChannelPermissions: []base.ChannelPermission{{ChannelID: string(ch.ID), ReadOnly: true}}}
		mgmtKeyCtx := WithAccess(ctx, Access{Subject: "key_1", Management: true})
		if _, err := op.Execute(mgmtKeyCtx, agenttool.ResolvedTool{}, jsontext.Value(`{}`)); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("scoped key execution got %v, want PermissionDenied", err)
		}

		accounts.user = auth.Principal{Subject: "mo_peer", Kind: auth.InstanceLink, ChannelPermissions: []base.ChannelPermission{{ChannelID: string(ch.ID), ReadOnly: true}}}
		linkCtx := WithAccess(ctx, Access{Subject: "mo_peer", Management: true})
		if _, err := op.Execute(linkCtx, agenttool.ResolvedTool{}, jsontext.Value(`{}`)); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("instance link execution got %v, want PermissionDenied", err)
		}

		accounts.user = auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true}
		mgmtCtx := WithAccess(ctx, Access{Subject: auth.LocalAdmin, Management: true})
		raw, err := op.Execute(mgmtCtx, agenttool.ResolvedTool{}, jsontext.Value(`{"keyword":"VIP note"}`))
		if err != nil {
			t.Fatalf("management admin directory.search failed: %v", err)
		}
		var out struct {
			Items []struct {
				SourceID    string `json:"sourceID"`
				IdentityURI string `json:"identityURI"`
				NotePreview string `json:"notePreview"`
			} `json:"items"`
			Coverage struct {
				ExcludedChannels []struct {
					ChannelID string `json:"channelID"`
					Reason    string `json:"reason"`
				} `json:"excludedChannels"`
			} `json:"coverage"`
		}
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Items) != 1 || out.Items[0].SourceID != "u1" || out.Items[0].IdentityURI != aliceURI || out.Items[0].NotePreview != "VIP note" {
			t.Fatalf("unexpected directory.search items: %+v", out.Items)
		}
		if len(out.Coverage.ExcludedChannels) != 1 || out.Coverage.ExcludedChannels[0].ChannelID != string(remoteChID) || out.Coverage.ExcludedChannels[0].Reason != model.DirectoryExcludedReasonRemote {
			t.Fatalf("unexpected directory.search coverage: %+v", out.Coverage)
		}

		getIn, _ := json.Marshal(map[string]any{"uri": aliceURI})
		getRaw, err := getOp.Execute(mgmtCtx, agenttool.ResolvedTool{}, getIn)
		if err != nil {
			t.Fatalf("identity.get failed: %v", err)
		}
		var detail struct {
			IdentityURI string `json:"identityURI"`
			Name        string `json:"name"`
			Note        string `json:"note"`
		}
		if err := json.Unmarshal([]byte(getRaw), &detail); err != nil {
			t.Fatal(err)
		}
		if detail.IdentityURI != aliceURI || detail.Name != "Alice" || detail.Note != "VIP note" {
			t.Fatalf("unexpected identity.get output: %+v", detail)
		}

		annIn, _ := json.Marshal(map[string]any{"uri": aliceURI, "note": "Updated note"})
		annRaw, err := annotateOp.Execute(mgmtCtx, agenttool.ResolvedTool{}, annIn)
		if err != nil {
			t.Fatalf("identity.annotate failed: %v", err)
		}
		if err := json.Unmarshal([]byte(annRaw), &detail); err != nil {
			t.Fatal(err)
		}
		if detail.Note != "Updated note" {
			t.Fatalf("unexpected identity.annotate output: %+v", detail)
		}

		if err := store.SaveGroup(ctx, model.Group{ChannelID: ch.ID, ID: "grp_presales", Name: "Presales"}, nil); err != nil {
			t.Fatal(err)
		}
		grpURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindGroup, "grp_presales")
		batchIn, _ := json.Marshal(map[string]any{"uris": []string{aliceURI, grpURI}, "addLabels": []string{"售前", "重点"}})
		batchRaw, err := annotateOp.Execute(mgmtCtx, agenttool.ResolvedTool{}, batchIn)
		if err != nil {
			t.Fatalf("batch identity.annotate failed: %v", err)
		}
		var batchOut struct {
			Updated int `json:"updated"`
			Items   []struct {
				IdentityURI string   `json:"identityURI"`
				Note        string   `json:"note"`
				Labels      []string `json:"labels"`
			} `json:"items"`
		}
		if err := json.Unmarshal([]byte(batchRaw), &batchOut); err != nil {
			t.Fatal(err)
		}
		if batchOut.Updated != 2 || len(batchOut.Items) != 2 || batchOut.Items[0].Note != "Updated note" || len(batchOut.Items[0].Labels) != 2 {
			t.Fatalf("unexpected batch identity.annotate output: %+v", batchOut)
		}

		dirLabelIn, _ := json.Marshal(map[string]any{"labels": []string{"售前", "重点"}, "kind": "group"})
		dirLabelRaw, err := op.Execute(mgmtCtx, agenttool.ResolvedTool{}, dirLabelIn)
		if err != nil {
			t.Fatalf("directory.search(labels) failed: %v", err)
		}
		var labelSearchOut struct {
			Items []struct {
				IdentityURI string   `json:"identityURI"`
				Labels      []string `json:"labels"`
			} `json:"items"`
		}
		if err := json.Unmarshal([]byte(dirLabelRaw), &labelSearchOut); err != nil {
			t.Fatal(err)
		}
		if len(labelSearchOut.Items) != 1 || labelSearchOut.Items[0].IdentityURI != grpURI || len(labelSearchOut.Items[0].Labels) != 2 {
			t.Fatalf("unexpected directory.search(labels) output: %+v", labelSearchOut)
		}
	})
}
