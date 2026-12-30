package db_test

import (
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestDeleteLocalChannelWithOptions(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		ctx := t.Context()

		chKeep, err := s.EnsureChannel(ctx, "wechat", "local_keep")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.SaveContact(ctx, model.Contact{
			ChannelID: chKeep.ID, ID: "u1", Name: "Alice", DisplayName: "Alice Snapshot", AvatarURL: "https://example.invalid/a.png",
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveGroup(ctx, model.Group{
			ChannelID: chKeep.ID, ID: "g1", Name: "Engineering", DisplayName: "Eng Group",
		}, nil); err != nil {
			t.Fatal(err)
		}
		u1URI := uri.FormatIdentityURI(string(chKeep.ID), model.IdentityKindContact, "u1")

		if err := s.DeleteLocalChannelWithOptions(ctx, chKeep.ID, model.DeleteRemoteChannelOptions{DeleteEntities: false}); err != nil {
			t.Fatalf("DeleteLocalChannelWithOptions(keep): %v", err)
		}
		if _, err := s.Channel(ctx, string(chKeep.ID)); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("channel still exists: %v", err)
		}
		var contactCount int64
		if err := h.Read().WithContext(ctx).Model(&model.Contact{}).Where("channel_id = ?", chKeep.ID).Count(&contactCount).Error; err != nil {
			t.Fatal(err)
		}
		if contactCount != 0 {
			t.Fatalf("expected L1 contacts purged, got %d", contactCount)
		}
		var idRow model.Identity
		if err := h.Read().WithContext(ctx).Where("identity_uri = ?", u1URI).First(&idRow).Error; err != nil {
			t.Fatalf("expected L2 identity retained: %v", err)
		}
		if idRow.LastName != "Alice Snapshot" || idRow.LastAvatar != "https://example.invalid/a.png" {
			t.Fatalf("expected frozen snapshot on L2 identity, got %+v", idRow)
		}
		tomb, err := s.ChannelTombstone(ctx, chKeep.ID)
		if err != nil || tomb.ArchiveReason != model.ArchiveReasonChannelRemoved {
			t.Fatalf("expected channel_removed tombstone, got %+v err=%v", tomb, err)
		}

		chDeep, err := s.EnsureChannel(ctx, "wechat", "local_deep")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.SaveContact(ctx, model.Contact{ChannelID: chDeep.ID, ID: "u2", Name: "Bob"}); err != nil {
			t.Fatal(err)
		}
		u2URI := uri.FormatIdentityURI(string(chDeep.ID), model.IdentityKindContact, "u2")
		if err := h.Write().WithContext(ctx).Create(&model.IdentityLabel{
			IdentityURI: u2URI, Label: "vip", Source: "manual",
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(ctx).Create(&model.IdentityLabelSuppression{
			IdentityURI: u2URI, Label: "spam",
		}).Error; err != nil {
			t.Fatal(err)
		}
		personID := base.NewPersonID()
		if err := h.Write().WithContext(ctx).Create(&model.Person{ID: personID, DisplayName: "Bob Person"}).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(ctx).Create(&model.PersonAccount{
			PersonID: personID, IdentityURI: u2URI,
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(ctx).Create(&model.PersonLinkExclusion{
			URIA: u2URI, URIB: u1URI,
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(ctx).Create(&model.EntityRelation{
			ID: base.NewRelationID(), SourceURI: u2URI, TargetURI: u1URI, Category: "work", ForwardLabel: "colleague",
		}).Error; err != nil {
			t.Fatal(err)
		}

		if err := s.DeleteLocalChannelWithOptions(ctx, chDeep.ID, model.DeleteRemoteChannelOptions{DeleteEntities: true}); err != nil {
			t.Fatalf("DeleteLocalChannelWithOptions(deep): %v", err)
		}
		for name, query := range map[string]func() (int64, error){
			"identities": func() (int64, error) {
				var c int64
				return c, h.Read().WithContext(ctx).Model(&model.Identity{}).Where("channel_id = ?", chDeep.ID).Count(&c).Error
			},
			"identity_labels": func() (int64, error) {
				var c int64
				return c, h.Read().WithContext(ctx).Model(&model.IdentityLabel{}).Where("identity_uri = ?", u2URI).Count(&c).Error
			},
			"identity_label_suppressions": func() (int64, error) {
				var c int64
				return c, h.Read().WithContext(ctx).Model(&model.IdentityLabelSuppression{}).Where("identity_uri = ?", u2URI).Count(&c).Error
			},
			"person_accounts": func() (int64, error) {
				var c int64
				return c, h.Read().WithContext(ctx).Model(&model.PersonAccount{}).Where("identity_uri = ?", u2URI).Count(&c).Error
			},
			"person_link_exclusions": func() (int64, error) {
				var c int64
				return c, h.Read().WithContext(ctx).Model(&model.PersonLinkExclusion{}).Where("uri_a = ? OR uri_b = ?", u2URI, u2URI).Count(&c).Error
			},
			"entity_relations": func() (int64, error) {
				var c int64
				return c, h.Read().WithContext(ctx).Model(&model.EntityRelation{}).Where("source_uri = ? OR target_uri = ?", u2URI, u2URI).Count(&c).Error
			},
		} {
			c, err := query()
			if err != nil {
				t.Fatalf("count %s: %v", name, err)
			}
			if c != 0 {
				t.Fatalf("expected 0 rows in %s after deep delete, got %d", name, c)
			}
		}
	})
}

func TestDeleteRemoteChannelWithOptionsDeepEntities(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		ctx := t.Context()
		if _, err := s.EnsureMorning(ctx); err != nil {
			t.Fatal(err)
		}
		owner := base.NewMorningID()
		ch := model.Channel{
			ID: base.NewChannelID(), MorningID: owner, ChannelType: "feishu", AccountID: "remote_deep", Name: "Feishu",
		}
		if err := s.SaveRemoteChannels(ctx, remoteItems(ch)); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveContact(ctx, model.Contact{ChannelID: ch.ID, ID: "r1", Name: "Remote User"}); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteRemoteChannelWithOptions(ctx, ch.ID, model.DeleteRemoteChannelOptions{DeleteEntities: true}); err != nil {
			t.Fatalf("DeleteRemoteChannelWithOptions(deep): %v", err)
		}
		var cnt int64
		if err := h.Read().WithContext(ctx).Model(&model.Identity{}).Where("channel_id = ?", ch.ID).Count(&cnt).Error; err != nil {
			t.Fatal(err)
		}
		if cnt != 0 {
			t.Fatalf("expected 0 identities after remote deep delete, got %d", cnt)
		}
	})
}
