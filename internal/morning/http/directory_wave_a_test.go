package http

import (
	"bytes"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	entityservice "github.com/vibeidle/morning/internal/morning/service/entity"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestDirectoryWaveANonAdminByteEquivalenceAndInstanceLinkRejection(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		if _, err := store.EnsureMorning(ctx); err != nil {
			t.Fatal(err)
		}
		chVisible, err := store.SaveInfo(ctx, model.Channel{ChannelType: "discord", AccountID: "vis-1", DisplayName: "Visible"})
		if err != nil {
			t.Fatal(err)
		}
		chHidden, err := store.SaveInfo(ctx, model.Channel{ChannelType: "feishu", AccountID: "hid-1", DisplayName: "Hidden"})
		if err != nil {
			t.Fatal(err)
		}

		if err := store.SaveContact(ctx, model.Contact{
			ChannelID: chVisible.ID,
			ID:        "alice",
			Name:      "陈明",
			Phones:    sqltype.StringList{"13900001111"},
			IsContact: true,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{
			ChannelID: chVisible.ID,
			ID:        "charlie",
			Name:      "周杰",
			Phones:    sqltype.StringList{"13900002222"},
			IsContact: true,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{
			ChannelID: chHidden.ID,
			ID:        "secret-bob",
			Name:      "秘密联系人",
			Phones:    sqltype.StringList{"13900002222"},
			IsContact: true,
		}); err != nil {
			t.Fatal(err)
		}

		aliceURI := uri.FormatIdentityURI(string(chVisible.ID), model.IdentityKindContact, "alice")
		charlieURI := uri.FormatIdentityURI(string(chVisible.ID), model.IdentityKindContact, "charlie")
		hiddenBobURI := uri.FormatIdentityURI(string(chHidden.ID), model.IdentityKindContact, "secret-bob")
		noteOrphanURI := uri.FormatIdentityURI(string(chVisible.ID), model.IdentityKindContact, "secret-note-orphan")

		entSvc := entityservice.New(store)
		if err := entSvc.InitializeLabels(ctx); err != nil {
			t.Fatal(err)
		}
		s := &Service{entities: entSvc}

		principals := map[string]*auth.Principal{
			"admin": {Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true},
			"nonadmin": {
				Kind:               auth.APIKey,
				APIKeyID:           "key_nonadmin",
				Subject:            "key-nonadmin",
				ChannelPermissions: []base.ChannelPermission{{ChannelID: string(chVisible.ID), ReadOnly: true}},
			},
			"instlink": {
				Kind:               auth.InstanceLink,
				Subject:            "link-remote",
				ChannelPermissions: []base.ChannelPermission{{ChannelID: string(chVisible.ID), ReadOnly: true}},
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
		api.GET("/directory", s.requireEntities, s.handleDirectory)
		api.GET("/directory/summary", s.requireEntities, s.handleDirectorySummary)
		s.initIdentityRouter(api)
		s.initPersonRouter(api)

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

		call("instlink", http.MethodGet, "/api/v1/directory", "", http.StatusForbidden)
		call("instlink", http.MethodGet, "/api/v1/directory/summary", "", http.StatusForbidden)
		call("instlink", http.MethodGet, "/api/v1/identities/labels", "", http.StatusForbidden)

		baseDir := call("nonadmin", http.MethodGet, "/api/v1/directory?collapsePersons=true&limit=50", "", http.StatusOK)
		baseSummary := call("nonadmin", http.MethodGet, "/api/v1/directory/summary?collapsePersons=true", "", http.StatusOK)
		baseOrphanSearch := call("nonadmin", http.MethodGet, "/api/v1/directory?keyword=secret-note-orphan", "", http.StatusOK)

		noteBody1, _ := json.Marshal(map[string]any{"uri": aliceURI, "note": "VIP secret admin note"})
		call("admin", http.MethodPost, "/api/v1/identities/annotate", string(noteBody1), http.StatusOK)
		noteBody2, _ := json.Marshal(map[string]any{"uri": noteOrphanURI, "note": "Orphan admin note"})
		call("admin", http.MethodPost, "/api/v1/identities/annotate", string(noteBody2), http.StatusOK)

		linkBody, _ := json.Marshal(map[string]any{
			"identityURIs": []string{charlieURI, hiddenBobURI},
			"displayName":  "隐藏真实姓名",
		})
		linkRaw := call("admin", http.MethodPost, "/api/v1/persons/link", string(linkBody), http.StatusOK)
		var linked struct {
			Data PersonResp `json:"data"`
		}
		if err := json.Unmarshal(linkRaw, &linked); err != nil || linked.Data.ID == "" {
			t.Fatalf("unexpected link resp: %s (%v)", linkRaw, err)
		}

		afterDir := call("nonadmin", http.MethodGet, "/api/v1/directory?collapsePersons=true&limit=50", "", http.StatusOK)
		afterSummary := call("nonadmin", http.MethodGet, "/api/v1/directory/summary?collapsePersons=true", "", http.StatusOK)
		afterOrphanSearch := call("nonadmin", http.MethodGet, "/api/v1/directory?keyword=secret-note-orphan", "", http.StatusOK)
		if !bytes.Equal(baseDir, afterDir) {
			t.Fatalf("M11/F4 violation: non-admin directory changed!\nbefore: %s\nafter:  %s", baseDir, afterDir)
		}
		if !bytes.Equal(baseSummary, afterSummary) {
			t.Fatalf("M11 violation: non-admin summary changed!\nbefore: %s\nafter:  %s", baseSummary, afterSummary)
		}
		if !bytes.Equal(baseOrphanSearch, afterOrphanSearch) {
			t.Fatalf("M11 violation: note-only orphan leaked to non-admin exact sourceID search!\nbefore: %s\nafter:  %s", baseOrphanSearch, afterOrphanSearch)
		}

		clearOrphanNote, _ := json.Marshal(map[string]any{"uri": noteOrphanURI, "note": ""})
		call("admin", http.MethodPost, "/api/v1/identities/annotate", string(clearOrphanNote), http.StatusOK)
		clearAliceNote, _ := json.Marshal(map[string]any{"uri": aliceURI, "note": ""})
		call("admin", http.MethodPost, "/api/v1/identities/annotate", string(clearAliceNote), http.StatusOK)

		afterClearDir := call("nonadmin", http.MethodGet, "/api/v1/directory?collapsePersons=true&limit=50", "", http.StatusOK)
		afterClearSummary := call("nonadmin", http.MethodGet, "/api/v1/directory/summary?collapsePersons=true", "", http.StatusOK)
		afterClearOrphanSearch := call("nonadmin", http.MethodGet, "/api/v1/directory?keyword=secret-note-orphan", "", http.StatusOK)
		afterClearArchived := call("nonadmin", http.MethodGet, "/api/v1/directory?archived=true", "", http.StatusOK)
		if !bytes.Equal(baseDir, afterClearDir) || !bytes.Equal(baseSummary, afterClearSummary) || !bytes.Equal(baseOrphanSearch, afterClearOrphanSearch) {
			t.Fatalf("M4 violation: clearing admin note leaked to non-admin!\ndir=%s\nsummary=%s\norphan=%s", afterClearDir, afterClearSummary, afterClearOrphanSearch)
		}
		if strings.Contains(string(afterClearArchived), "secret-note-orphan") {
			t.Fatalf("M4 violation: cleared note-only orphan leaked in archived view: %s", afterClearArchived)
		}

		updBody, _ := json.Marshal(map[string]any{"displayName": "周杰 (更新)", "note": "核心人脉"})
		updRaw := call("admin", http.MethodPut, "/api/v1/persons/"+linked.Data.ID, string(updBody), http.StatusOK)
		if !strings.Contains(string(updRaw), `"displayName":"周杰 (更新)"`) || !strings.Contains(string(updRaw), `"note":"核心人脉"`) {
			t.Fatalf("unexpected PUT person resp: %s", updRaw)
		}

		unlinkBody, _ := json.Marshal(map[string]any{"identityURI": hiddenBobURI})
		call("admin", http.MethodPost, "/api/v1/persons/unlink", string(unlinkBody), http.StatusOK)

		afterUnlinkDir := call("nonadmin", http.MethodGet, "/api/v1/directory?collapsePersons=true&limit=50", "", http.StatusOK)
		if !bytes.Equal(baseDir, afterUnlinkDir) {
			t.Fatalf("M11 violation: non-admin directory drifted after unlink!\nbefore: %s\nafter:  %s", baseDir, afterUnlinkDir)
		}

		exBody, _ := json.Marshal(map[string]any{"uriA": charlieURI, "uriB": hiddenBobURI, "reason": "同名不同人"})
		call("admin", http.MethodPost, "/api/v1/persons/exclusions", string(exBody), http.StatusOK)
		exListRaw := call("admin", http.MethodGet, "/api/v1/persons/exclusions?uri="+url.QueryEscape(charlieURI), "", http.StatusOK)
		if !strings.Contains(string(exListRaw), `"reason":"同名不同人"`) {
			t.Fatalf("expected exclusion in list, got %s", exListRaw)
		}
		call("admin", http.MethodDelete, "/api/v1/persons/exclusions?uriA="+url.QueryEscape(charlieURI)+"&uriB="+url.QueryEscape(hiddenBobURI), "", http.StatusOK)
		sugRaw := call("admin", http.MethodGet, "/api/v1/persons/suggestions?uri="+url.QueryEscape(charlieURI)+"&limit=10", "", http.StatusOK)
		if !strings.Contains(string(sugRaw), `"reason":"phone"`) {
			t.Fatalf("expected phone suggestion restored after DELETE exclusion, got %s", sugRaw)
		}
	})
}

func TestDirectoryTuningHTTPContract(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		if _, err := store.EnsureMorning(ctx); err != nil {
			t.Fatal(err)
		}
		chDC, err := store.SaveInfo(ctx, model.Channel{ChannelType: "discord", AccountID: "dc-tune", DisplayName: "Discord"})
		if err != nil {
			t.Fatal(err)
		}
		chCodex, err := store.SaveInfo(ctx, model.Channel{ChannelType: "codex", AccountID: "codex-tune", DisplayName: "Codex"})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{
			ChannelID: chDC.ID,
			ID:        "f1",
			Name:      "小张",
			Remark:    "张总",
			Country:   "中国",
			Province:  "上海",
			City:      "浦东",
			Signature: "专注基础设施",
			IsContact: true,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveGroup(ctx, model.Group{
			ChannelID:    chDC.ID,
			ID:           "g1",
			Name:         "核心群",
			Announcement: "群公告首行\n群公告次行",
		}, []model.GroupMember{
			{ChannelID: chDC.ID, GroupID: "g1", ContactID: "f1"},
			{ChannelID: chDC.ID, GroupID: "g1", ContactID: "s1", NickName: "路人甲"},
		}); err != nil {
			t.Fatal(err)
		}

		entSvc := entityservice.New(store)
		if err := entSvc.InitializeLabels(ctx); err != nil {
			t.Fatal(err)
		}
		s := &Service{entities: entSvc}
		router := gin.New()
		router.Use(func(c *gin.Context) {
			c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}))
			c.Next()
		})
		api := router.Group("/api/v1")
		api.GET("/directory", s.requireEntities, s.handleDirectory)
		api.GET("/directory/summary", s.requireEntities, s.handleDirectorySummary)

		doGet := func(path string) []byte {
			t.Helper()
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
			if w.Code != http.StatusOK {
				t.Fatalf("GET %s = %d (%s)", path, w.Code, w.Body.String())
			}
			return w.Body.Bytes()
		}

		var dirResp SuccessResp[DirectoryResp]
		if err := json.Unmarshal(doGet("/api/v1/directory?includeMembers=true&limit=1"), &dirResp); err != nil {
			t.Fatal(err)
		}
		if dirResp.Data.Total != 3 || len(dirResp.Data.Items) != 1 {
			t.Fatalf("directory total=%d len=%d, want total=3 len=1", dirResp.Data.Total, len(dirResp.Data.Items))
		}

		var friendResp SuccessResp[DirectoryResp]
		if err := json.Unmarshal(doGet("/api/v1/directory?friendsOnly=true&limit=10"), &friendResp); err != nil {
			t.Fatal(err)
		}
		if friendResp.Data.Total != 1 || len(friendResp.Data.Items) != 1 {
			t.Fatalf("friendsOnly total=%d len=%d, want 1", friendResp.Data.Total, len(friendResp.Data.Items))
		}
		fItem := friendResp.Data.Items[0]
		if fItem.NickName != "小张" || fItem.Country != "中国" || fItem.Province != "上海" || fItem.City != "浦东" || fItem.Signature != "专注基础设施" {
			t.Fatalf("friend metadata mismatch: %+v", fItem)
		}

		var grpResp SuccessResp[DirectoryResp]
		if err := json.Unmarshal(doGet("/api/v1/directory?kind=group&limit=10"), &grpResp); err != nil {
			t.Fatal(err)
		}
		if grpResp.Data.Total != 1 || grpResp.Data.Items[0].MemberCount != 2 || grpResp.Data.Items[0].Announcement != "群公告首行" {
			t.Fatalf("group metadata mismatch: %+v", grpResp.Data)
		}

		var sumResp SuccessResp[DirectorySummaryResp]
		if err := json.Unmarshal(doGet("/api/v1/directory/summary?collapsePersons=true&includeMembers=true"), &sumResp); err != nil {
			t.Fatal(err)
		}
		if sumResp.Data.Counts.Friends != 1 || sumResp.Data.Counts.All != 3 || sumResp.Data.Counts.Contact != 2 || sumResp.Data.Counts.Group != 1 {
			t.Fatalf("summary counts mismatch: %+v", sumResp.Data.Counts)
		}
		for _, ch := range sumResp.Data.Channels {
			if ch.ChannelID == string(chCodex.ID) {
				t.Fatalf("codex channel with 0 entries should be omitted from summary: %+v", sumResp.Data.Channels)
			}
		}
	})
}
