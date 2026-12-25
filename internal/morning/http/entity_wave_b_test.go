package http

import (
	"bytes"
	"encoding/base64"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	entityservice "github.com/vibeidle/morning/internal/morning/service/entity"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestWaveBBackupMigrationGateMessagesGroupsMembersAndM11(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		home := t.TempDir()
		if _, err := store.EnsureMorning(ctx); err != nil {
			t.Fatal(err)
		}
		ch1, err := store.SaveInfo(ctx, model.Channel{ChannelType: "discord", AccountID: "wb-ch1", DisplayName: "Discord Main"})
		if err != nil {
			t.Fatal(err)
		}
		ch2, err := store.SaveInfo(ctx, model.Channel{ChannelType: "feishu", AccountID: "wb-ch2", DisplayName: "Feishu Secret"})
		if err != nil {
			t.Fatal(err)
		}

		if err := store.SaveContact(ctx, model.Contact{
			ChannelID: ch1.ID,
			ID:        "lin",
			Name:      "林疏影",
			Remark:    "Evelyn",
			Phones:    sqltype.StringList{"13800138001"},
			Emails:    sqltype.StringList{"evelyn@example.com"},
			Company:   "Acme",
			Job:       "VP",
			IsContact: true,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{
			ChannelID: ch2.ID,
			ID:        "lin-hidden",
			Name:      "秘密林疏影",
			Phones:    sqltype.StringList{"13800138001"},
			IsContact: true,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveGroup(ctx, model.Group{
			ChannelID:    ch1.ID,
			ID:           "grp1",
			Name:         "核心项目群",
			OwnerID:      "lin",
			Announcement: "第一行公告\n第二行详细排期与规则",
		}, []model.GroupMember{
			{ChannelID: ch1.ID, GroupID: "grp1", ContactID: "lin", Name: "林疏影", DisplayName: "林疏影", SortName: "lin", NickName: "疏影"},
			{ChannelID: ch1.ID, GroupID: "grp1", ContactID: "stranger1", Name: "张三", DisplayName: "张三", SortName: "zhangsan", NickName: "三哥"},
		}); err != nil {
			t.Fatal(err)
		}

		legacyDir := filepath.Join(home, "backup", string(ch1.ID), "db")
		if err := os.MkdirAll(legacyDir, 0o755); err != nil {
			t.Fatal(err)
		}
		legacyPath := filepath.Join(legacyDir, "backup.db")
		cfg := database.DefaultConfig(database.SQLite)
		cfg.SQLite.Path = legacyPath
		legacyHandle, err := database.Open(ctx, cfg, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		if err := legacyHandle.AutoMigrate(ctx, &model.Channel{}, &model.Contact{}, &model.Group{}, &model.GroupMember{}, &model.BackupSession{}, &model.Message{}, &model.BackupFile{}); err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC().Truncate(time.Second)
		if err := db.SaveBackupSession(ctx, legacyHandle, model.Session{
			ID:              "sess-dm",
			ChannelID:       ch1.ID,
			Name:            "林疏影",
			ContactID:       "lin",
			LastMessageTime: now.Add(-1 * time.Minute),
			Content:         "DM hello",
		}, now); err != nil {
			t.Fatal(err)
		}
		if err := db.SaveBackupSession(ctx, legacyHandle, model.Session{
			ID:              "sess-grp",
			ChannelID:       ch1.ID,
			Name:            "核心项目群",
			GroupID:         "grp1",
			LastMessageTime: now,
			Content:         "Group hello",
		}, now); err != nil {
			t.Fatal(err)
		}
		emptyArr, _ := sqltype.ParseJSON([]byte("[]"))
		for _, msg := range []model.Message{
			{ID: "m1", ChannelID: ch1.ID, SessionID: "sess-dm", SenderID: "lin", SenderName: "林疏影", Time: now.Add(-2 * time.Minute), Type: "text", Content: "DM message 1", Media: emptyArr, Mentions: emptyArr},
			{ID: "m2", ChannelID: ch1.ID, SessionID: "sess-grp", SenderID: "lin", SenderName: "林疏影", Time: now.Add(-1 * time.Minute), Type: "text", Content: "Group message 2", Media: emptyArr, Mentions: emptyArr},
			{ID: "m3", ChannelID: ch1.ID, SessionID: "sess-grp", SenderID: "stranger1", SenderName: "张三", Time: now, Type: "text", Content: "Other member msg", Media: emptyArr, Mentions: emptyArr},
		} {
			if err := db.SaveBackupEvent(ctx, legacyHandle, msg, false); err != nil {
				t.Fatal(err)
			}
		}
		if err := legacyHandle.Close(); err != nil {
			t.Fatal(err)
		}

		chSvc, err := channelservice.New(2, channelservice.ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 100}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = chSvc.Close() })
		if err := chSvc.StartBackups(ctx, home, nil); err != nil {
			t.Fatal(err)
		}
		entSvc := entityservice.New(store)
		if err := entSvc.InitializeLabels(ctx); err != nil {
			t.Fatal(err)
		}
		entSvc.SetChannelReader(chSvc)

		s := &Service{entities: entSvc, channels: chSvc}
		principals := map[string]*auth.Principal{
			"admin": {Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true},
			"nonadmin": {
				Kind:               auth.APIKey,
				APIKeyID:           "key_nonadmin",
				Subject:            "key-nonadmin",
				ChannelPermissions: []base.ChannelPermission{{ChannelID: string(ch1.ID), ReadOnly: true}},
			},
			"instlink": {
				Kind:               auth.InstanceLink,
				Subject:            "link-remote",
				ChannelPermissions: []base.ChannelPermission{{ChannelID: string(ch1.ID), ReadOnly: true}},
			},
		}

		router := gin.New()
		router.Use(func(c *gin.Context) {
			if p := principals[c.GetHeader("X-Test-Principal")]; p != nil {
				c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), p))
			}
			c.Next()
		})
		api := router.Group("/api/v1")
		api.GET("/identities/detail", s.requireEntities, s.handleIdentityDetail)
		api.GET("/identities/stats", s.requireEntities, s.handleIdentityStats)
		api.GET("/identities/groups", s.requireEntities, s.handleIdentityGroups)
		api.GET("/identities/messages", s.requireEntities, s.handleIdentityMessages)
		api.GET("/identities/sessions", s.requireEntities, s.handleIdentitySessions)
		s.initIdentityRouter(api)
		s.initPersonRouter(api)
		api.GET("/channels/:channelID/groups/:groupID/members", s.handleMembers)

		call := func(who, method, path, body string, want int) []byte {
			t.Helper()
			r := httptest.NewRequest(method, path, strings.NewReader(body))
			r.Header.Set("X-Test-Principal", who)
			if body != "" {
				r.Header.Set("Content-Type", "application/json")
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			if w.Code != want {
				t.Fatalf("%s %s %s: status %d (%s), want %d", who, method, path, w.Code, w.Body.String(), want)
			}
			return w.Body.Bytes()
		}

		linURI := uri.FormatIdentityURI(string(ch1.ID), model.IdentityKindContact, "lin")
		linHiddenURI := uri.FormatIdentityURI(string(ch2.ID), model.IdentityKindContact, "lin-hidden")
		grpURI := uri.FormatIdentityURI(string(ch1.ID), model.IdentityKindGroup, "grp1")

		for _, ep := range []string{
			"/api/v1/identities/detail?uri=" + url.QueryEscape(linURI),
			"/api/v1/identities/stats?uri=" + url.QueryEscape(linURI),
			"/api/v1/identities/groups?uri=" + url.QueryEscape(linURI),
			"/api/v1/identities/messages?uri=" + url.QueryEscape(linURI),
			"/api/v1/identities/sessions?uri=" + url.QueryEscape(linURI),
		} {
			call("instlink", http.MethodGet, ep, "", http.StatusForbidden)
		}
		call("admin", http.MethodGet, "/api/v1/identities/stats", "", http.StatusBadRequest)
		call("nonadmin", http.MethodGet, "/api/v1/identities/stats?uri="+url.QueryEscape(linHiddenURI), "", http.StatusNotFound)
		rawPendingStats := call("nonadmin", http.MethodGet, "/api/v1/identities/stats?uri="+url.QueryEscape(linURI), "", http.StatusOK)
		var pendingStats struct {
			Data IdentityStatsResp `json:"data"`
		}
		if err := json.Unmarshal(rawPendingStats, &pendingStats); err != nil {
			t.Fatal(err)
		}
		if pendingStats.Data.MessageCount30d != nil || len(pendingStats.Data.Coverage.IndexPending) != 1 {
			t.Fatalf("expected indexPending stats for legacy backup, got %+v", pendingStats.Data)
		}

		rawPendingDetail := call("admin", http.MethodGet, "/api/v1/identities/detail?uri="+url.QueryEscape(linURI), "", http.StatusOK)
		var pendingDet struct {
			Data IdentityDetailResp `json:"data"`
		}
		if err := json.Unmarshal(rawPendingDetail, &pendingDet); err != nil {
			t.Fatal(err)
		}
		if pendingDet.Data.Stats == nil || pendingDet.Data.Stats.MessageCount30d != nil || pendingDet.Data.Coverage == nil || len(pendingDet.Data.Coverage.IndexPending) != 1 {
			t.Fatalf("M9 violation: legacy backup GET must disclose indexPending with nil messageCount30d, got stats=%+v cov=%+v", pendingDet.Data.Stats, pendingDet.Data.Coverage)
		}

		rawPendingMsgs := call("admin", http.MethodGet, "/api/v1/identities/messages?uri="+url.QueryEscape(linURI), "", http.StatusOK)
		var pendingMsgs struct {
			Data IdentityMessagesResp `json:"data"`
		}
		if err := json.Unmarshal(rawPendingMsgs, &pendingMsgs); err != nil {
			t.Fatal(err)
		}
		if len(pendingMsgs.Data.Items) != 0 || len(pendingMsgs.Data.Coverage.IndexPending) != 1 {
			t.Fatalf("M9 violation: legacy backup messages GET must not full-scan, got %+v", pendingMsgs.Data)
		}

		if _, err := chSvc.UpdateMessageBackup(ctx, ch1.ID, true); err != nil {
			t.Fatal(err)
		}

		rawMigratedDetail := call("admin", http.MethodGet, "/api/v1/identities/detail?uri="+url.QueryEscape(linURI), "", http.StatusOK)
		var migratedDet struct {
			Data IdentityDetailResp `json:"data"`
		}
		if err := json.Unmarshal(rawMigratedDetail, &migratedDet); err != nil {
			t.Fatal(err)
		}
		if migratedDet.Data.Stats == nil || migratedDet.Data.Stats.MessageCount30d == nil || *migratedDet.Data.Stats.MessageCount30d != 2 {
			t.Fatalf("M9 migration gate failed: expected messageCount30d=2 after Enable, got %+v", migratedDet.Data.Stats)
		}
		if migratedDet.Data.AggregatedProfile == nil || migratedDet.Data.AggregatedProfile.Company != "Acme" || len(migratedDet.Data.Accounts) != 1 {
			t.Fatalf("expected complete aggregatedProfile and accounts[], got %+v", migratedDet.Data)
		}

		rawGrpDetail := call("admin", http.MethodGet, "/api/v1/identities/detail?uri="+url.QueryEscape(grpURI), "", http.StatusOK)
		var grpDet struct {
			Data IdentityDetailResp `json:"data"`
		}
		if err := json.Unmarshal(rawGrpDetail, &grpDet); err != nil {
			t.Fatal(err)
		}
		if grpDet.Data.GroupProfile == nil || grpDet.Data.GroupProfile.Announcement != "第一行公告\n第二行详细排期与规则" || grpDet.Data.GroupProfile.MemberCount != 2 {
			t.Fatalf("expected complete groupProfile announcement & memberCount=2, got %+v", grpDet.Data.GroupProfile)
		}

		rawAllMsgs := call("admin", http.MethodGet, "/api/v1/identities/messages?uri="+url.QueryEscape(linURI)+"&limit=1", "", http.StatusOK)
		var page1 struct {
			Data IdentityMessagesResp `json:"data"`
		}
		if err := json.Unmarshal(rawAllMsgs, &page1); err != nil {
			t.Fatal(err)
		}
		if len(page1.Data.Items) != 1 || page1.Data.Items[0].MessageID != "m2" || page1.Data.Items[0].SessionKind != "group" || !page1.Data.HasMoreAfter || page1.Data.AfterCursor == "" {
			t.Fatalf("expected page1 m2 (group) with cursor, got %+v", page1.Data)
		}
		rawPage2 := call("admin", http.MethodGet, "/api/v1/identities/messages?uri="+url.QueryEscape(linURI)+"&limit=1&after="+url.QueryEscape(page1.Data.AfterCursor), "", http.StatusOK)
		var page2 struct {
			Data IdentityMessagesResp `json:"data"`
		}
		if err := json.Unmarshal(rawPage2, &page2); err != nil {
			t.Fatal(err)
		}
		if len(page2.Data.Items) != 1 || page2.Data.Items[0].MessageID != "m1" || page2.Data.Items[0].SessionKind != "dm" || page2.Data.HasMoreAfter {
			t.Fatalf("expected page2 m1 (dm) with no more, got %+v", page2.Data)
		}
		call("admin", http.MethodGet, "/api/v1/identities/messages?uri="+url.QueryEscape(linURI)+"&sessionKind=dm&after="+url.QueryEscape(page1.Data.AfterCursor), "", http.StatusBadRequest)

		rawSessions := call("admin", http.MethodGet, "/api/v1/identities/sessions?uri="+url.QueryEscape(linURI), "", http.StatusOK)
		var sessResp struct {
			Data IdentitySessionsResp `json:"data"`
		}
		if err := json.Unmarshal(rawSessions, &sessResp); err != nil {
			t.Fatal(err)
		}
		if len(sessResp.Data.Items) != 1 || sessResp.Data.Items[0].SessionID != "sess-dm" {
			t.Fatalf("expected 1 DM session sess-dm, got %+v", sessResp.Data)
		}

		rawMembersKW := call("admin", http.MethodGet, "/api/v1/channels/"+string(ch1.ID)+"/groups/grp1/members?keyword=lsy", "", http.StatusOK)
		if !strings.Contains(string(rawMembersKW), `"contactID":"lin"`) || !strings.Contains(string(rawMembersKW), `"role":"owner"`) || strings.Contains(string(rawMembersKW), `"contactID":"stranger1"`) {
			t.Fatalf("M10 pinyin member search failed: %s", rawMembersKW)
		}
		rawMembersStr := call("admin", http.MethodGet, "/api/v1/channels/"+string(ch1.ID)+"/groups/grp1/members?filter=stranger", "", http.StatusOK)
		if !strings.Contains(string(rawMembersStr), `"contactID":"stranger1"`) || strings.Contains(string(rawMembersStr), `"contactID":"lin"`) {
			t.Fatalf("M10 stranger member filter failed: %s", rawMembersStr)
		}
		call("admin", http.MethodGet, "/api/v1/channels/"+string(ch1.ID)+"/groups/grp1/members?flush=1&keyword=lsy", "", http.StatusBadRequest)
		call("admin", http.MethodGet, "/api/v1/channels/"+string(ch1.ID)+"/groups/grp1/members?flush=1&filter=friend", "", http.StatusBadRequest)

		baseDet := call("nonadmin", http.MethodGet, "/api/v1/identities/detail?uri="+url.QueryEscape(linURI), "", http.StatusOK)
		baseGrps := call("nonadmin", http.MethodGet, "/api/v1/identities/groups?uri="+url.QueryEscape(linURI), "", http.StatusOK)
		baseMsgs := call("nonadmin", http.MethodGet, "/api/v1/identities/messages?uri="+url.QueryEscape(linURI), "", http.StatusOK)
		baseSess := call("nonadmin", http.MethodGet, "/api/v1/identities/sessions?uri="+url.QueryEscape(linURI), "", http.StatusOK)

		noteBody, _ := json.Marshal(map[string]any{"uri": linURI, "note": "Secret admin note"})
		call("admin", http.MethodPost, "/api/v1/identities/annotate", string(noteBody), http.StatusOK)
		linkBody, _ := json.Marshal(map[string]any{"identityURIs": []string{linURI, linHiddenURI}, "displayName": "绝密主档名"})
		call("admin", http.MethodPost, "/api/v1/persons/link", string(linkBody), http.StatusOK)

		afterDet := call("nonadmin", http.MethodGet, "/api/v1/identities/detail?uri="+url.QueryEscape(linURI), "", http.StatusOK)
		afterGrps := call("nonadmin", http.MethodGet, "/api/v1/identities/groups?uri="+url.QueryEscape(linURI), "", http.StatusOK)
		afterMsgs := call("nonadmin", http.MethodGet, "/api/v1/identities/messages?uri="+url.QueryEscape(linURI), "", http.StatusOK)
		afterSess := call("nonadmin", http.MethodGet, "/api/v1/identities/sessions?uri="+url.QueryEscape(linURI), "", http.StatusOK)
		if !bytes.Equal(baseDet, afterDet) || !bytes.Equal(baseGrps, afterGrps) || !bytes.Equal(baseMsgs, afterMsgs) || !bytes.Equal(baseSess, afterSess) {
			t.Fatalf("M11 violation: non-admin Wave B responses drifted after admin note & hidden Person link!\ndet before=%s\ndet after=%s", baseDet, afterDet)
		}

		if err := chSvc.DeleteMessageBackup(ctx, ch1.ID); err != nil {
			t.Fatal(err)
		}
		afterDelDet := call("admin", http.MethodGet, "/api/v1/identities/detail?uri="+url.QueryEscape(linURI), "", http.StatusOK)
		if !strings.Contains(string(afterDelDet), `"unbackedChannels"`) {
			t.Fatalf("expected unbackedChannels after DeleteMessageBackup, got %s", afterDelDet)
		}
	})
}

func TestWaveBEntityBlockersM4ToM10(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		home := t.TempDir()
		if _, err := store.EnsureMorning(ctx); err != nil {
			t.Fatal(err)
		}
		ch1, err := store.SaveInfo(ctx, model.Channel{ChannelType: "discord", AccountID: "acc-b1", DisplayName: "DC-1"})
		if err != nil {
			t.Fatal(err)
		}
		ch2, err := store.SaveInfo(ctx, model.Channel{ChannelType: "feishu", AccountID: "acc-b2", DisplayName: "FS-2"})
		if err != nil {
			t.Fatal(err)
		}
		chHidden, err := store.SaveInfo(ctx, model.Channel{ChannelType: "mail", AccountID: "acc-bh", DisplayName: "Mail-H"})
		if err != nil {
			t.Fatal(err)
		}
		chExtra, err := store.SaveInfo(ctx, model.Channel{ChannelType: "slack", AccountID: "acc-bx", DisplayName: "Slack-X"})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: ch1.ID, ID: "alice", Name: "Alice", DisplayName: "Alice", Company: "Acme", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: ch2.ID, ID: "alice2", Name: "Alice FS", DisplayName: "Alice FS", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: chHidden.ID, ID: "alice_h", Name: "Alice Hidden", DisplayName: "Alice Hidden", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveGroup(ctx, model.Group{ChannelID: ch1.ID, ID: "known_grp", Name: "Known Group", DisplayName: "Known Group", OwnerID: "alice"}, []model.GroupMember{
			{ChannelID: ch1.ID, GroupID: "known_grp", ContactID: "alice", Name: "Alice", DisplayName: "Alice"},
		}); err != nil {
			t.Fatal(err)
		}

		openBackup := func(chID base.ChannelID) *database.Handle {
			t.Helper()
			dir := filepath.Join(home, "backup", string(chID), "db")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			cfg := database.DefaultConfig(database.SQLite)
			cfg.SQLite.Path = filepath.Join(dir, "backup.db")
			h, err := database.Open(ctx, cfg, zerolog.Nop())
			if err != nil {
				t.Fatal(err)
			}
			if err := db.InitBackup(ctx, h); err != nil {
				t.Fatal(err)
			}
			return h
		}

		now := time.Now().UTC().Truncate(time.Second)
		bh := openBackup(ch1.ID)
		if err := db.SaveBackupSession(ctx, bh, model.Session{ChannelID: ch1.ID, ID: "s-dm", ContactID: "alice", Name: "Alice", LastMessageTime: now}, now); err != nil {
			t.Fatal(err)
		}
		if err := db.SaveBackupSession(ctx, bh, model.Session{ChannelID: ch1.ID, ID: "s-grp", GroupID: "known_grp", Name: "Known Group", LastMessageTime: now}, now); err != nil {
			t.Fatal(err)
		}
		emptyArr, err := sqltype.ParseJSON([]byte("[]"))
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range []model.Message{
			{ChannelID: ch1.ID, SessionID: "s-dm", ID: "m1", SenderID: "alice", SenderName: "Alice", Time: now.Add(-1 * time.Minute), Type: "text", Content: "dm msg 1", Media: emptyArr, Mentions: emptyArr},
			{ChannelID: ch1.ID, SessionID: "s-dm", ID: "m2", SenderID: "alice", SenderName: "Alice", Time: now.Add(-2 * time.Minute), Type: "text", Content: "dm msg 2", Media: emptyArr, Mentions: emptyArr},
			{ChannelID: ch1.ID, SessionID: "s-grp", ID: "m3", SenderID: "alice", SenderName: "Alice", Time: now.Add(-3 * time.Minute), Type: "text", Content: "grp msg 1", Media: emptyArr, Mentions: emptyArr},
		} {
			if err := db.SaveBackupEvent(ctx, bh, m, false); err != nil {
				t.Fatal(err)
			}
		}
		for _, idx := range []string{"idx_backup_sessions_contact", "idx_backup_sessions_group"} {
			if err := bh.Write().WithContext(ctx).Exec("DROP INDEX IF EXISTS " + idx).Error; err != nil {
				t.Fatal(err)
			}
		}
		_ = bh.Close()

		bh2 := openBackup(ch2.ID)
		_ = bh2.Close()

		chSvc, err := channelservice.New(2, channelservice.ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 100}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = chSvc.Close() })
		if err := chSvc.StartBackups(ctx, home, nil); err != nil {
			t.Fatal(err)
		}
		entSvc := entityservice.New(store)
		if err := entSvc.InitializeLabels(ctx); err != nil {
			t.Fatal(err)
		}
		entSvc.SetChannelReader(chSvc)
		svc := &Service{entities: entSvc, channels: chSvc}
		gin.SetMode(gin.TestMode)
		router := gin.New()
		principals := map[string]*auth.Principal{
			"admin": {Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true},
			"reader": {
				Subject:  "reader",
				Kind:     auth.APIKey,
				APIKeyID: "key_reader",
				ChannelPermissions: []base.ChannelPermission{
					{ChannelID: string(ch1.ID), ReadOnly: true},
					{ChannelID: string(ch2.ID), ReadOnly: true},
				},
			},
			"reader1": {
				Subject:  "reader1",
				Kind:     auth.APIKey,
				APIKeyID: "key_reader1",
				ChannelPermissions: []base.ChannelPermission{
					{ChannelID: string(ch1.ID), ReadOnly: true},
				},
			},
			"link": {
				Subject: "mo_peer",
				Kind:    auth.InstanceLink,
				ChannelPermissions: []base.ChannelPermission{
					{ChannelID: string(ch1.ID), ReadOnly: true},
				},
			},
		}
		api := router.Group("/api/v1", func(c *gin.Context) {
			if p, ok := principals[c.GetHeader("X-Test-Role")]; ok {
				c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), p))
			}
			c.Next()
		})
		api.GET("/identities/detail", svc.handleIdentityDetail)
		api.GET("/identities/groups", svc.handleIdentityGroups)
		api.GET("/identities/messages", svc.handleIdentityMessages)
		api.GET("/identities/sessions", svc.handleIdentitySessions)
		api.POST("/identities/annotate", svc.handleAnnotateIdentities)
		api.PUT("/identities/note", svc.handleUpdateIdentityNote)
		api.POST("/persons/link", svc.handleLinkPerson)
		api.GET("/channels/:channelID/groups/:groupID/members", svc.handleMembers)

		call := func(role, method, target, body string, wantCode int) []byte {
			t.Helper()
			req := httptest.NewRequest(method, target, strings.NewReader(body))
			req.Header.Set("X-Test-Role", role)
			if body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != wantCode {
				t.Fatalf("%s %s (%s) = %d want %d: %s", method, target, role, rec.Code, wantCode, rec.Body.String())
			}
			return rec.Body.Bytes()
		}

		aliceURI := uri.FormatIdentityURI(string(ch1.ID), model.IdentityKindContact, "alice")
		alice2URI := uri.FormatIdentityURI(string(ch2.ID), model.IdentityKindContact, "alice2")
		aliceHURI := uri.FormatIdentityURI(string(chHidden.ID), model.IdentityKindContact, "alice_h")

		rawPartial := call("admin", http.MethodGet, "/api/v1/identities/messages?uri="+url.QueryEscape(aliceURI)+"&scope=account&sessionKind=all", "", http.StatusOK)
		var partialResp struct {
			Data IdentityMessagesResp `json:"data"`
		}
		if err := json.Unmarshal(rawPartial, &partialResp); err != nil {
			t.Fatal(err)
		}
		if len(partialResp.Data.Items) != 1 || partialResp.Data.Items[0].MessageID != "m3" || len(partialResp.Data.Coverage.IndexPending) != 1 {
			t.Fatalf("M8 violation: partial index all-stream dropped ready group message or missed indexPending: %s", rawPartial)
		}

		rawNullStat := call("admin", http.MethodGet, "/api/v1/identities/detail?uri="+url.QueryEscape(aliceURI)+"&scope=account", "", http.StatusOK)
		if !strings.Contains(string(rawNullStat), `"messageCount30d":null`) {
			t.Fatalf("M9 violation: expected explicit null messageCount30d on unindexed backup: %s", rawNullStat)
		}
		rawZeroStat := call("admin", http.MethodGet, "/api/v1/identities/detail?uri="+url.QueryEscape(alice2URI)+"&scope=account", "", http.StatusOK)
		if !strings.Contains(string(rawZeroStat), `"messageCount30d":0`) {
			t.Fatalf("M9 violation: expected explicit 0 messageCount30d on indexed empty backup: %s", rawZeroStat)
		}

		if _, err := chSvc.UpdateMessageBackup(ctx, ch1.ID, true); err != nil {
			t.Fatal(err)
		}

		call("admin", http.MethodPost, "/api/v1/identities/annotate",
			`{"uri":"`+aliceURI+`","note":"admin secret","profileOverrides":{"company":"EditedCorp"}}`, http.StatusOK)
		call("admin", http.MethodPost, "/api/v1/persons/link",
			`{"identityURIs":["`+aliceURI+`","`+alice2URI+`"],"displayName":"Secret Person Name"}`, http.StatusOK)

		rawNonAdminDet := call("reader", http.MethodGet, "/api/v1/identities/detail?uri="+url.QueryEscape(aliceURI), "", http.StatusOK)
		var detMap struct {
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(rawNonAdminDet, &detMap); err != nil {
			t.Fatal(err)
		}
		for _, forbidden := range []string{"profileOverrides", "note", "noteSource", "noteUpdatedAt", "firstSeen", "updatedAt", "pendingSuggestions", "dismissedPairs"} {
			if _, exists := detMap.Data[forbidden]; exists {
				t.Fatalf("M4 violation: non-admin detail contains forbidden key %q: %s", forbidden, rawNonAdminDet)
			}
		}
		personObj, ok := detMap.Data["person"].(map[string]any)
		if !ok {
			t.Fatalf("M4 violation: expected restricted person object for 2 visible accounts: %s", rawNonAdminDet)
		}
		if _, hasPID := personObj["personID"]; !hasPID {
			t.Fatalf("M4 violation: restricted person missing personID: %s", rawNonAdminDet)
		}
		if cnt, _ := personObj["accountCount"].(float64); int(cnt) != 2 {
			t.Fatalf("M4 violation: restricted person accountCount want 2 got %v", personObj["accountCount"])
		}
		for _, forbidden := range []string{"id", "note", "createdAt", "updatedAt"} {
			if _, exists := personObj[forbidden]; exists {
				t.Fatalf("M4 violation: restricted person contains forbidden key %q: %s", forbidden, rawNonAdminDet)
			}
		}
		accs, _ := detMap.Data["accounts"].([]any)
		for _, item := range accs {
			accObj, _ := item.(map[string]any)
			if _, exists := accObj["profileOverrides"]; exists {
				t.Fatalf("M4 violation: non-admin account contains profileOverrides: %s", rawNonAdminDet)
			}
		}

		unknownContact := uri.FormatIdentityURI(string(ch1.ID), model.IdentityKindContact, "unknown_x")
		unknownGroup := uri.FormatIdentityURI(string(ch1.ID), model.IdentityKindGroup, "unknown_x")
		beforeUnkDet := call("reader", http.MethodGet, "/api/v1/identities/detail?uri="+url.QueryEscape(unknownContact), "", http.StatusOK)
		beforeUnkMsg := call("reader", http.MethodGet, "/api/v1/identities/messages?uri="+url.QueryEscape(unknownContact), "", http.StatusOK)
		call("admin", http.MethodPut, "/api/v1/identities/note", `{"uri":"`+unknownGroup+`","note":"secret opposite kind"}`, http.StatusOK)
		afterUnkDet := call("reader", http.MethodGet, "/api/v1/identities/detail?uri="+url.QueryEscape(unknownContact), "", http.StatusOK)
		afterUnkMsg := call("reader", http.MethodGet, "/api/v1/identities/messages?uri="+url.QueryEscape(unknownContact), "", http.StatusOK)
		if !bytes.Equal(beforeUnkDet, afterUnkDet) || !bytes.Equal(beforeUnkMsg, afterUnkMsg) {
			t.Fatalf("M5 violation: opposite-kind admin note mutated non-admin view!\nbefore=%s\nafter=%s", beforeUnkDet, afterUnkDet)
		}
		call("admin", http.MethodPut, "/api/v1/identities/note", `{"uri":"`+unknownGroup+`","note":""}`, http.StatusOK)
		clearedUnkDet := call("reader", http.MethodGet, "/api/v1/identities/detail?uri="+url.QueryEscape(unknownContact), "", http.StatusOK)
		if !bytes.Equal(beforeUnkDet, clearedUnkDet) {
			t.Fatalf("M5 violation: clearing opposite-kind admin note mutated non-admin view")
		}

		call("link", http.MethodGet, "/api/v1/channels/"+string(ch1.ID)+"/groups/known_grp/members?keyword=alice", "", http.StatusForbidden)
		call("link", http.MethodGet, "/api/v1/channels/"+string(ch1.ID)+"/groups/known_grp/members?filter=friend", "", http.StatusForbidden)
		rawLinkLegacy := call("link", http.MethodGet, "/api/v1/channels/"+string(ch1.ID)+"/groups/known_grp/members", "", http.StatusOK)
		for _, enhancedKey := range []string{`"identityURI"`, `"isFriend"`, `"role"`, `"avatarURL"`} {
			if strings.Contains(string(rawLinkLegacy), enhancedKey) {
				t.Fatalf("M6 violation: legacy InstanceLink members response leaked enhanced key %s: %s", enhancedKey, rawLinkLegacy)
			}
		}

		call("admin", http.MethodGet, "/api/v1/channels/"+string(ch1.ID)+"/groups/known_grp/members?flush=1&keyword=", "", http.StatusBadRequest)
		call("admin", http.MethodGet, "/api/v1/channels/"+string(ch1.ID)+"/groups/known_grp/members?flush=1&filter=%20", "", http.StatusBadRequest)

		rawPage1 := call("reader1", http.MethodGet, "/api/v1/identities/messages?uri="+url.QueryEscape(aliceURI)+"&limit=1", "", http.StatusOK)
		var p1 struct {
			Data IdentityMessagesResp `json:"data"`
		}
		if err := json.Unmarshal(rawPage1, &p1); err != nil {
			t.Fatal(err)
		}
		if !p1.Data.HasMoreAfter || p1.Data.AfterCursor == "" {
			t.Fatalf("expected cursor on page 1: %s", rawPage1)
		}

		rawCurBytes, err := base64.RawURLEncoding.Strict().DecodeString(p1.Data.AfterCursor)
		if err != nil {
			t.Fatal(err)
		}
		var curObj map[string]any
		if err := json.Unmarshal(rawCurBytes, &curObj); err != nil {
			t.Fatal(err)
		}
		curObj["c"] = string(chExtra.ID)
		curObj["t"] = 0
		tamperedOut, _ := json.Marshal(curObj)
		call("reader1", http.MethodGet, "/api/v1/identities/messages?uri="+url.QueryEscape(aliceURI)+"&limit=1&after="+url.QueryEscape(base64.RawURLEncoding.EncodeToString(tamperedOut)), "", http.StatusBadRequest)

		_ = json.Unmarshal(rawCurBytes, &curObj)
		curObj["t"] = 0
		tamperedTime, _ := json.Marshal(curObj)
		call("reader1", http.MethodGet, "/api/v1/identities/messages?uri="+url.QueryEscape(aliceURI)+"&limit=1&after="+url.QueryEscape(base64.RawURLEncoding.EncodeToString(tamperedTime)), "", http.StatusBadRequest)

		call("admin", http.MethodPost, "/api/v1/persons/link",
			`{"identityURIs":["`+aliceURI+`","`+aliceHURI+`"]}`, http.StatusOK)
		call("reader1", http.MethodGet, "/api/v1/identities/messages?uri="+url.QueryEscape(aliceURI)+"&limit=1&after="+url.QueryEscape(p1.Data.AfterCursor), "", http.StatusOK)
	})
}

func TestWaveBHiddenPersonLinkAdminNoteDoesNotMutateViewerKind(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		if _, err := store.EnsureMorning(ctx); err != nil {
			t.Fatal(err)
		}
		chA, err := store.SaveInfo(ctx, model.Channel{ChannelType: "discord", AccountID: "m5-ch-a", DisplayName: "Ch-A"})
		if err != nil {
			t.Fatal(err)
		}
		chB, err := store.SaveInfo(ctx, model.Channel{ChannelType: "feishu", AccountID: "m5-ch-b", DisplayName: "Ch-B-Hidden"})
		if err != nil {
			t.Fatal(err)
		}
		chC, err := store.SaveInfo(ctx, model.Channel{ChannelType: "slack", AccountID: "m5-ch-c", DisplayName: "Ch-C"})
		if err != nil {
			t.Fatal(err)
		}

		entSvc := entityservice.New(store)
		if err := entSvc.InitializeLabels(ctx); err != nil {
			t.Fatal(err)
		}
		svc := &Service{entities: entSvc}
		gin.SetMode(gin.TestMode)
		router := gin.New()
		principals := map[string]*auth.Principal{
			"admin": {Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true},
			"readerA": {
				Subject:  "reader-a",
				Kind:     auth.APIKey,
				APIKeyID: "key_reader_a",
				ChannelPermissions: []base.ChannelPermission{
					{ChannelID: string(chA.ID), ReadOnly: true},
				},
			},
			"readerAC": {
				Subject:  "reader-ac",
				Kind:     auth.APIKey,
				APIKeyID: "key_reader_ac",
				ChannelPermissions: []base.ChannelPermission{
					{ChannelID: string(chA.ID), ReadOnly: true},
					{ChannelID: string(chC.ID), ReadOnly: true},
				},
			},
		}
		api := router.Group("/api/v1", func(c *gin.Context) {
			if p, ok := principals[c.GetHeader("X-Test-Role")]; ok {
				c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), p))
			}
			c.Next()
		})
		api.GET("/identities/detail", svc.handleIdentityDetail)
		api.GET("/identities/groups", svc.handleIdentityGroups)
		api.GET("/identities/messages", svc.handleIdentityMessages)
		api.GET("/identities/sessions", svc.handleIdentitySessions)
		api.PUT("/identities/note", svc.handleUpdateIdentityNote)
		api.POST("/identities/annotate", svc.handleAnnotateIdentities)
		api.POST("/persons/link", svc.handleLinkPerson)
		api.POST("/persons/unlink", svc.handleUnlinkPerson)

		call := func(role, method, target, body string, wantCode int) []byte {
			t.Helper()
			req := httptest.NewRequest(method, target, strings.NewReader(body))
			req.Header.Set("X-Test-Role", role)
			if body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != wantCode {
				t.Fatalf("%s %s (%s) = %d want %d: %s", method, target, role, rec.Code, wantCode, rec.Body.String())
			}
			return rec.Body.Bytes()
		}

		readSnapshot := func(role, targetURI string) [4][]byte {
			t.Helper()
			q := url.QueryEscape(targetURI)
			return [4][]byte{
				call(role, http.MethodGet, "/api/v1/identities/detail?uri="+q, "", http.StatusOK),
				call(role, http.MethodGet, "/api/v1/identities/groups?uri="+q, "", http.StatusOK),
				call(role, http.MethodGet, "/api/v1/identities/messages?uri="+q, "", http.StatusOK),
				call(role, http.MethodGet, "/api/v1/identities/sessions?uri="+q, "", http.StatusOK),
			}
		}
		assertEqualSnapshot := func(label string, baseSnap, gotSnap [4][]byte) {
			t.Helper()
			names := [4]string{"detail", "groups", "messages", "sessions"}
			for i := range 4 {
				if !bytes.Equal(baseSnap[i], gotSnap[i]) {
					t.Fatalf("M5 violation (%s/%s): non-admin response drifted!\nbase=%s\ngot =%s", label, names[i], baseSnap[i], gotSnap[i])
				}
			}
		}

		bare1Contact := uri.FormatIdentityURI(string(chA.ID), model.IdentityKindContact, "bare")
		bare1Group := uri.FormatIdentityURI(string(chA.ID), model.IdentityKindGroup, "bare")
		hidden1 := uri.FormatIdentityURI(string(chB.ID), model.IdentityKindContact, "private")

		call("admin", http.MethodPost, "/api/v1/persons/link",
			`{"identityURIs":["`+bare1Contact+`","`+hidden1+`"],"displayName":"Secret Link 1"}`, http.StatusOK)
		order1Base := readSnapshot("readerA", bare1Group)
		if !strings.Contains(string(order1Base[0]), `"kind":"group"`) || strings.Contains(string(order1Base[0]), `"person":`) {
			t.Fatalf("expected initial group kind without person, got %s", order1Base[0])
		}
		call("admin", http.MethodPut, "/api/v1/identities/note",
			`{"uri":"`+bare1Contact+`","note":"secret note v1"}`, http.StatusOK)
		assertEqualSnapshot("link-then-write", order1Base, readSnapshot("readerA", bare1Group))
		call("admin", http.MethodPut, "/api/v1/identities/note",
			`{"uri":"`+bare1Contact+`","note":"secret note v2"}`, http.StatusOK)
		assertEqualSnapshot("link-then-edit", order1Base, readSnapshot("readerA", bare1Group))
		call("admin", http.MethodPut, "/api/v1/identities/note",
			`{"uri":"`+bare1Contact+`","note":""}`, http.StatusOK)
		assertEqualSnapshot("link-then-clear", order1Base, readSnapshot("readerA", bare1Group))
		call("admin", http.MethodPost, "/api/v1/persons/unlink",
			`{"identityURI":"`+hidden1+`"}`, http.StatusOK)
		assertEqualSnapshot("link-then-unlink", order1Base, readSnapshot("readerA", bare1Group))

		bare2Contact := uri.FormatIdentityURI(string(chA.ID), model.IdentityKindContact, "bare_rev")
		bare2Group := uri.FormatIdentityURI(string(chA.ID), model.IdentityKindGroup, "bare_rev")
		hidden2 := uri.FormatIdentityURI(string(chB.ID), model.IdentityKindContact, "private_rev")

		order2Base := readSnapshot("readerA", bare2Group)
		call("admin", http.MethodPut, "/api/v1/identities/note",
			`{"uri":"`+bare2Contact+`","note":"secret rev note"}`, http.StatusOK)
		assertEqualSnapshot("write-first", order2Base, readSnapshot("readerA", bare2Group))
		call("admin", http.MethodPost, "/api/v1/persons/link",
			`{"identityURIs":["`+bare2Contact+`","`+hidden2+`"],"displayName":"Secret Link 2"}`, http.StatusOK)
		assertEqualSnapshot("write-then-link", order2Base, readSnapshot("readerA", bare2Group))
		call("admin", http.MethodPut, "/api/v1/identities/note",
			`{"uri":"`+bare2Contact+`","note":""}`, http.StatusOK)
		assertEqualSnapshot("write-then-clear", order2Base, readSnapshot("readerA", bare2Group))
		call("admin", http.MethodPost, "/api/v1/persons/unlink",
			`{"identityURI":"`+hidden2+`"}`, http.StatusOK)
		assertEqualSnapshot("write-then-unlink", order2Base, readSnapshot("readerA", bare2Group))

		visContactA := uri.FormatIdentityURI(string(chA.ID), model.IdentityKindContact, "vis_pair")
		visGroupA := uri.FormatIdentityURI(string(chA.ID), model.IdentityKindGroup, "vis_pair")
		visContactC := uri.FormatIdentityURI(string(chC.ID), model.IdentityKindContact, "vis_pair_c")
		call("admin", http.MethodPut, "/api/v1/identities/note",
			`{"uri":"`+visContactA+`","note":"note on visible pair"}`, http.StatusOK)
		call("admin", http.MethodPost, "/api/v1/persons/link",
			`{"identityURIs":["`+visContactA+`","`+visContactC+`"]}`, http.StatusOK)
		detReaderAC := call("readerAC", http.MethodGet, "/api/v1/identities/detail?uri="+url.QueryEscape(visGroupA), "", http.StatusOK)
		if !strings.Contains(string(detReaderAC), `"kind":"contact"`) || !strings.Contains(string(detReaderAC), `"accountCount":2`) {
			t.Fatalf("expected 2-visible-account readerAC to preserve frozen contact kind and restricted person, got %s", detReaderAC)
		}
		detReaderA := call("readerA", http.MethodGet, "/api/v1/identities/detail?uri="+url.QueryEscape(visGroupA), "", http.StatusOK)
		if !strings.Contains(string(detReaderA), `"kind":"group"`) || strings.Contains(string(detReaderA), `"person":`) {
			t.Fatalf("expected 1-visible-account readerA to ignore note+hidden-sibling row, got %s", detReaderA)
		}

		labeledContact := uri.FormatIdentityURI(string(chA.ID), model.IdentityKindContact, "labeled_bare")
		labeledGroup := uri.FormatIdentityURI(string(chA.ID), model.IdentityKindGroup, "labeled_bare")
		call("admin", http.MethodPost, "/api/v1/identities/annotate",
			`{"uri":"`+labeledContact+`","note":"with label","addLabels":["vip"]}`, http.StatusOK)
		detLabeled := call("readerA", http.MethodGet, "/api/v1/identities/detail?uri="+url.QueryEscape(labeledGroup), "", http.StatusOK)
		if !strings.Contains(string(detLabeled), `"kind":"contact"`) || !strings.Contains(string(detLabeled), `"vip"`) {
			t.Fatalf("expected independent manual label to preserve frozen contact kind, got %s", detLabeled)
		}
	})
}
