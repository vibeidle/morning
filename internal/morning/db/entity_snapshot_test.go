package db_test

import (
	"io"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestIdentityLastNameSnapshotSyncAndKindFreeze(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		ctx := t.Context()
		ch, err := s.EnsureChannel(ctx, "discord", "snap-acct")
		if err != nil {
			t.Fatal(err)
		}

		if err := s.SaveContact(ctx, model.Contact{
			ChannelID:   ch.ID,
			ID:          "dc_zhangsan",
			DisplayName: "张三-展示名",
			Remark:      "张三-备注",
			Name:        "张三-原名",
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveGroup(ctx, model.Group{
			ChannelID:   ch.ID,
			ID:          "grp_vip",
			DisplayName: "VIP项目群",
			Name:        "原始群名",
		}, []model.GroupMember{
			{ChannelID: ch.ID, GroupID: "grp_vip", ContactID: "dc_stranger", DisplayName: "路人甲"},
		}); err != nil {
			t.Fatal(err)
		}

		contactURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "dc_zhangsan")
		groupURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindGroup, "grp_vip")
		strangerURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "dc_stranger")

		contactDet, err := s.UpsertIdentityNote(ctx, contactURI, "核心合作伙伴", model.IdentityNoteSourceHuman)
		if err != nil {
			t.Fatal(err)
		}
		if contactDet.Name != "张三-展示名" {
			t.Fatalf("contact Name = %q, want %q", contactDet.Name, "张三-展示名")
		}

		groupDet, err := s.UpsertIdentityNote(ctx, groupURI, "项目总群", model.IdentityNoteSourceHuman)
		if err != nil {
			t.Fatal(err)
		}
		if groupDet.Name != "VIP项目群" {
			t.Fatalf("group Name = %q, want %q", groupDet.Name, "VIP项目群")
		}

		strangerDet, err := s.UpsertIdentityNote(ctx, strangerURI, "群内观察", model.IdentityNoteSourceAI)
		if err != nil {
			t.Fatal(err)
		}
		if strangerDet.Name != "路人甲" {
			t.Fatalf("stranger Name = %q, want %q", strangerDet.Name, "路人甲")
		}

		oldUpdated := sqltype.NormalizeTime(time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC))
		if err := h.Write().WithContext(ctx).Model(&model.Identity{}).Where("identity_uri = ?", contactURI).UpdateColumn("updated_at", oldUpdated).Error; err != nil {
			t.Fatal(err)
		}

		applyFull := func(seq int64, changes []db.SyncChange) {
			t.Helper()
			idx := 0
			err := s.ApplySyncStream(ctx, ch.ID, db.SyncCommit{
				Full:   true,
				Seq:    seq,
				Scopes: []string{"contacts", "groups", "members"},
				Count:  int64(len(changes)),
			}, func() (db.SyncChange, error) {
				if idx >= len(changes) {
					return db.SyncChange{}, io.EOF
				}
				c := changes[idx]
				idx++
				return c, nil
			})
			if err != nil {
				t.Fatalf("ApplySyncStream seq=%d: %v", seq, err)
			}
		}

		applyFull(1, []db.SyncChange{
			{Kind: "contacts", ID: "dc_zhangsan", Contact: model.Contact{ChannelID: ch.ID, ID: "dc_zhangsan", DisplayName: "张三-展示名", Remark: "张三-备注", Name: "张三-原名"}},
			{Kind: "groups", ID: "grp_vip", Group: model.Group{ChannelID: ch.ID, ID: "grp_vip", DisplayName: "VIP项目群", Name: "原始群名"}},
			{Kind: "members", GroupID: "grp_vip", ID: "dc_stranger", Member: model.GroupMember{ChannelID: ch.ID, GroupID: "grp_vip", ContactID: "dc_stranger", DisplayName: "路人甲"}},
		})

		afterUnchanged, err := s.Identity(ctx, contactURI)
		if err != nil {
			t.Fatal(err)
		}
		if afterUnchanged.UpdatedAt == nil || !afterUnchanged.UpdatedAt.Equal(oldUpdated) {
			t.Fatalf("unchanged sync modified updated_at: got %v, want %v", afterUnchanged.UpdatedAt, oldUpdated)
		}
		if afterUnchanged.Note != "核心合作伙伴" {
			t.Fatalf("sync overwrote note: got %q", afterUnchanged.Note)
		}

		applyFull(2, []db.SyncChange{
			{Kind: "contacts", ID: "dc_zhangsan", Contact: model.Contact{ChannelID: ch.ID, ID: "dc_zhangsan", DisplayName: "张三-新名", Name: "张三-新名"}},
			{Kind: "groups", ID: "grp_vip", Group: model.Group{ChannelID: ch.ID, ID: "grp_vip", DisplayName: "VIP核心群", Name: "VIP核心群"}},
		})

		afterRename, err := s.Identity(ctx, contactURI)
		if err != nil {
			t.Fatal(err)
		}
		if afterRename.UpdatedAt == nil || !afterRename.UpdatedAt.After(oldUpdated) {
			t.Fatalf("rename sync should advance updated_at: got %v, old %v", afterRename.UpdatedAt, oldUpdated)
		}
		if afterRename.Name != "张三-新名" || afterRename.Note != "核心合作伙伴" {
			t.Fatalf("renamed contact = %+v, want Name=%q and preserved note", afterRename, "张三-新名")
		}
		renameUpdated := *afterRename.UpdatedAt

		applyFull(3, nil)

		deletedContact, err := s.Identity(ctx, contactURI)
		if err != nil {
			t.Fatal(err)
		}
		if deletedContact.Name != "张三-新名" {
			t.Fatalf("deleted contact Name = %q, want fallback last_name %q", deletedContact.Name, "张三-新名")
		}
		if deletedContact.UpdatedAt == nil || !deletedContact.UpdatedAt.Equal(renameUpdated) {
			t.Fatalf("delete sync modified updated_at: got %v, want %v", deletedContact.UpdatedAt, renameUpdated)
		}

		deletedGroup, err := s.Identity(ctx, groupURI)
		if err != nil {
			t.Fatal(err)
		}
		if deletedGroup.Name != "VIP核心群" {
			t.Fatalf("deleted group Name = %q, want fallback last_name %q", deletedGroup.Name, "VIP核心群")
		}

		deletedStranger, err := s.Identity(ctx, strangerURI)
		if err != nil {
			t.Fatal(err)
		}
		if deletedStranger.Name != "路人甲" {
			t.Fatalf("deleted stranger Name = %q, want fallback last_name %q", deletedStranger.Name, "路人甲")
		}

		channels := []base.ChannelID{ch.ID}
		found, err := s.SearchDirectory(ctx, model.DirectoryFilter{LocalChannelIDs: channels, OrphanChannelIDs: channels, Keyword: "张三-新名", MatchNote: true}, model.Page{})
		if err != nil || len(found) != 1 || found[0].IdentityURI != contactURI {
			t.Fatalf("SearchDirectory keyword match on last_name failed: found=%+v err=%v", found, err)
		}

		var projected map[string]model.IdentityDetails
		if err := s.WorkspaceRead(ctx, func(w *db.WorkspaceTx) error {
			var err error
			projected, err = w.WorkspaceIdentitiesByURI([]string{contactURI, groupURI})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if projected[contactURI].Name != "张三-新名" || projected[groupURI].Name != "VIP核心群" {
			t.Fatalf("WorkspaceIdentitiesByURI fallback failed: %+v", projected)
		}

		oppositeKindURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindGroup, "dc_zhangsan")
		frozen, err := s.UpsertIdentityNote(ctx, oppositeKindURI, "更新备注", model.IdentityNoteSourceHuman)
		if err != nil {
			t.Fatal(err)
		}
		if frozen.IdentityURI != contactURI || frozen.Kind != model.IdentityKindContact {
			t.Fatalf("kind freeze violated: got uri=%q kind=%q, want uri=%q kind=%q", frozen.IdentityURI, frozen.Kind, contactURI, model.IdentityKindContact)
		}
		var count int64
		if err := h.Read().WithContext(ctx).Model(&model.Identity{}).Where("channel_id = ? AND source_id = ?", ch.ID, "dc_zhangsan").Count(&count).Error; err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Fatalf("expected 1 identity row for (ch, dc_zhangsan), got %d", count)
		}

		bareURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "raw_source_42")
		bare, err := s.Identity(ctx, bareURI)
		if err != nil {
			t.Fatal(err)
		}
		if bare.Name != "raw_source_42" {
			t.Fatalf("bare identity Name = %q, want sourceID %q", bare.Name, "raw_source_42")
		}
		var bareCount int64
		if err := h.Read().WithContext(ctx).Model(&model.Identity{}).Where("identity_uri = ?", bareURI).Count(&bareCount).Error; err != nil {
			t.Fatal(err)
		}
		if bareCount != 0 {
			t.Fatalf("read path Identity() must never write to identities, got %d rows", bareCount)
		}
	})
}
