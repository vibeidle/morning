package http

import (
	"encoding/json/v2"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestOfflineChannelDeletePreviewAndDeleteHTTP(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		ctx := t.Context()
		inst := newLinkInstance(t, h)
		home := t.TempDir()
		if err := inst.channels.StartBackups(ctx, home, nil); err != nil {
			t.Fatalf("StartBackups: %v", err)
		}
		backupHome := filepath.Join(home, "backup")

		ch, err := inst.store.EnsureChannel(ctx, "wechat", "acct_offline_1")
		if err != nil {
			t.Fatalf("EnsureChannel: %v", err)
		}
		if err := inst.store.SaveContact(ctx, model.Contact{ChannelID: ch.ID, ID: "c1", Name: "Alice", DisplayName: "Alice"}); err != nil {
			t.Fatalf("SaveContact c1: %v", err)
		}
		if err := inst.store.SaveContact(ctx, model.Contact{ChannelID: ch.ID, ID: "c2", Name: "Bob", DisplayName: "Bob"}); err != nil {
			t.Fatalf("SaveContact c2: %v", err)
		}
		if err := inst.store.SaveGroup(ctx, model.Group{ChannelID: ch.ID, ID: "g1", Name: "Core Team", DisplayName: "Core Team"}, nil); err != nil {
			t.Fatalf("SaveGroup g1: %v", err)
		}
		chBackupDir := filepath.Join(backupHome, string(ch.ID), "db")
		if err := os.MkdirAll(chBackupDir, 0o700); err != nil {
			t.Fatalf("mkdir backup: %v", err)
		}
		if err := os.WriteFile(filepath.Join(chBackupDir, "backup.db"), []byte("synthetic-backup-bytes"), 0o600); err != nil {
			t.Fatalf("write backup: %v", err)
		}
		rulesJSON, _ := sqltype.EncodeJSON([]model.SessionRules{{ChannelID: ch.ID}})
		actionJSON, _ := sqltype.EncodeJSON(map[string]any{"kind": "agent", "prompt": "hi"})
		emptySenders, _ := sqltype.EncodeJSON(model.SenderSelection{})
		emptyList, _ := sqltype.ParseJSON([]byte(`[]`))
		if err := inst.store.CreateAutomation(ctx, &model.Automation{
			ID:             base.NewTaskID(),
			Subject:        "admin",
			Name:           "Daily Briefing",
			Trigger:        "message",
			Enabled:        true,
			Senders:        emptySenders,
			SessionRules:   rulesJSON,
			MessageFilters: emptyList,
			Action:         actionJSON,
		}); err != nil {
			t.Fatalf("CreateAutomation: %v", err)
		}
		scopeJSON, _ := sqltype.EncodeJSON(model.WebhookScope{Channels: []model.SessionRules{{ChannelID: ch.ID}}})
		emptyMeta, _ := sqltype.ParseJSON([]byte(`{}`))
		if err := h.Write().WithContext(ctx).Create(&model.Webhook{
			ID:       base.NewWebhookID(),
			Name:     "ERP Sync",
			URL:      "https://erp.example.invalid/hook",
			Secret:   "whsec_dGVzdA==",
			Status:   "enabled",
			Events:   sqltype.StringList{"message.created"},
			Scope:    scopeJSON,
			Metadata: emptyMeta,
		}).Error; err != nil {
			t.Fatalf("create webhook: %v", err)
		}

		nonAdmin, err := inst.keys.Create(ctx, &model.APIKey{Name: "reader", AllChannels: true, AllChannelsReadOnly: true})
		if err != nil {
			t.Fatalf("create non-admin key: %v", err)
		}
		inst.request(t, http.MethodGet, "/api/v1/channels/"+string(ch.ID)+"/delete-preview", nonAdmin.Key, "", http.StatusForbidden)
		inst.request(t, http.MethodDelete, "/api/v1/channels/"+string(ch.ID), nonAdmin.Key, "", http.StatusForbidden)

		raw := inst.request(t, http.MethodGet, "/api/v1/channels/"+string(ch.ID)+"/delete-preview", inst.admin, "", http.StatusOK)
		var env struct {
			Data struct {
				Online               bool   `json:"online"`
				Remote               bool   `json:"remote"`
				LocalAgent           bool   `json:"localAgent"`
				LocalAgentEnabled    bool   `json:"localAgentEnabled"`
				HasActiveRemoteOffer bool   `json:"hasActiveRemoteOffer"`
				HasBackup            bool   `json:"hasBackup"`
				BackupBytes          *int64 `json:"backupBytes"`
				ContactsCount        int64  `json:"contactsCount"`
				GroupsCount          int64  `json:"groupsCount"`
				IdentitiesCount      int64  `json:"identitiesCount"`
				Impact               struct {
					Automations   int `json:"automations"`
					Webhooks      int `json:"webhooks"`
					PendingOutbox int `json:"pendingOutbox"`
				} `json:"impact"`
				AffectedAutomations []AffectedItemResp `json:"affectedAutomations"`
				AffectedWebhooks    []AffectedItemResp `json:"affectedWebhooks"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatalf("unmarshal preview: %v (raw=%s)", err, raw)
		}
		p := env.Data
		if p.Online || p.Remote || p.LocalAgent || p.LocalAgentEnabled || p.HasActiveRemoteOffer {
			t.Fatalf("unexpected flags in preview: %+v", p)
		}
		if !p.HasBackup || p.BackupBytes == nil || *p.BackupBytes <= 0 {
			t.Fatalf("expected HasBackup=true and BackupBytes>0, got %+v", p)
		}
		if p.ContactsCount != 2 || p.GroupsCount != 1 || p.IdentitiesCount != 3 {
			t.Fatalf("unexpected counts: %+v", p)
		}
		if p.Impact.Automations != 1 || p.Impact.Webhooks != 1 || p.Impact.PendingOutbox != 0 {
			t.Fatalf("unexpected impact: %+v", p.Impact)
		}
		if len(p.AffectedAutomations) != 1 || p.AffectedAutomations[0].Name != "Daily Briefing" {
			t.Fatalf("unexpected affectedAutomations: %+v", p.AffectedAutomations)
		}
		if len(p.AffectedWebhooks) != 1 || p.AffectedWebhooks[0].Name != "ERP Sync" {
			t.Fatalf("unexpected affectedWebhooks: %+v", p.AffectedWebhooks)
		}

		inst.request(t, http.MethodDelete, "/api/v1/channels/"+string(ch.ID)+"?deleteEntities=true&deleteBackup=true", inst.admin, "", http.StatusOK)

		if _, err := inst.store.Channel(ctx, string(ch.ID)); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("channel still exists after delete: err=%v", err)
		}
		var remainingIdentities int64
		if err := h.Read().WithContext(ctx).Model(&model.Identity{}).Where("channel_id = ?", ch.ID).Count(&remainingIdentities).Error; err != nil {
			t.Fatalf("count identities: %v", err)
		}
		if remainingIdentities != 0 {
			t.Fatalf("expected 0 identities after deleteEntities=true, got %d", remainingIdentities)
		}
		if _, err := os.Stat(filepath.Join(backupHome, string(ch.ID))); !os.IsNotExist(err) {
			t.Fatalf("expected backup dir removed, stat err=%v", err)
		}

		onlineCh := attachLinkedSource(t, inst, "acct_online_1")
		inst.request(t, http.MethodDelete, "/api/v1/channels/"+string(onlineCh.ID), inst.admin, "", http.StatusConflict)
		onlineRaw := inst.request(t, http.MethodGet, "/api/v1/channels/"+string(onlineCh.ID)+"/delete-preview", inst.admin, "", http.StatusOK)
		var onlineEnv struct {
			Data struct {
				Online bool `json:"online"`
			} `json:"data"`
		}
		if err := json.Unmarshal(onlineRaw, &onlineEnv); err != nil {
			t.Fatalf("unmarshal online preview: %v", err)
		}
		if !onlineEnv.Data.Online {
			t.Fatalf("expected online=true in preview for online channel")
		}
	})
}

func TestOfflineLocalChannelDeleteRetainsEntitiesAndBackupByDefault(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		ctx := t.Context()
		inst := newLinkInstance(t, h)
		home := t.TempDir()
		if err := inst.channels.StartBackups(ctx, home, nil); err != nil {
			t.Fatalf("StartBackups: %v", err)
		}
		backupHome := filepath.Join(home, "backup")

		ch, err := inst.store.EnsureChannel(ctx, "wechat", "acct_keep_1")
		if err != nil {
			t.Fatalf("EnsureChannel: %v", err)
		}
		if err := inst.store.SaveContact(ctx, model.Contact{ChannelID: ch.ID, ID: "c1", Name: "Alice", DisplayName: "Alice Display"}); err != nil {
			t.Fatalf("SaveContact: %v", err)
		}
		c1URI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "c1")
		chBackupFile := filepath.Join(backupHome, string(ch.ID), "db", "backup.db")
		if err := os.MkdirAll(filepath.Dir(chBackupFile), 0o700); err != nil {
			t.Fatalf("mkdir backup: %v", err)
		}
		if err := os.WriteFile(chBackupFile, []byte("keep-me"), 0o600); err != nil {
			t.Fatalf("write backup: %v", err)
		}

		inst.request(t, http.MethodDelete, "/api/v1/channels/"+string(ch.ID), inst.admin, "", http.StatusOK)

		if _, err := inst.store.Channel(ctx, string(ch.ID)); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("channel still exists: %v", err)
		}
		tomb, err := inst.store.ChannelTombstone(ctx, ch.ID)
		if err != nil || tomb.ArchiveReason != model.ArchiveReasonChannelRemoved {
			t.Fatalf("expected tombstone channel_removed, got %+v err=%v", tomb, err)
		}
		var idRow model.Identity
		if err := h.Read().WithContext(ctx).Where("identity_uri = ?", c1URI).First(&idRow).Error; err != nil {
			t.Fatalf("expected L2 identity retained: %v", err)
		}
		if idRow.LastName != "Alice Display" {
			t.Fatalf("expected frozen last_name 'Alice Display', got %q", idRow.LastName)
		}
		if _, err := os.Stat(chBackupFile); err != nil {
			t.Fatalf("expected backup file retained when deleteBackup=false, err=%v", err)
		}
	})
}
