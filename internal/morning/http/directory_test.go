package http

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	entityservice "github.com/vibeidle/morning/internal/morning/service/entity"
	"github.com/vibeidle/morning/pkg/database"
)

func TestDirectoryHTTPAuthMatrixAndCoverage(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		ch1, err := store.EnsureChannel(ctx, "discord", "dir-http-ch1")
		if err != nil {
			t.Fatal(err)
		}
		ch2, err := store.EnsureChannel(ctx, "feishu", "dir-http-ch2")
		if err != nil {
			t.Fatal(err)
		}
		remoteMorning := base.NewMorningID()
		remoteChID := base.NewChannelID()
		if err := store.SaveRemoteChannels(ctx, []model.RemoteChannel{{
			MorningName: "RemotePeer",
			Channel: model.Channel{
				ID:          remoteChID,
				MorningID:   remoteMorning,
				ChannelType: "discord",
				AccountID:   "remote-acct",
				Name:        "Remote Discord",
			},
		}}); err != nil {
			t.Fatal(err)
		}
		if err := store.SetChannelEnablement(ctx, remoteChID, model.ChannelEnablementEnabled); err != nil {
			t.Fatal(err)
		}

		if err := store.SaveContact(ctx, model.Contact{ChannelID: ch1.ID, ID: "u1", DisplayName: "Alice", SortName: "alice", Remark: "Partner"}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: ch2.ID, ID: "u2", DisplayName: "Bob", SortName: "bob"}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: ch1.ID, ID: "u_del", DisplayName: "DeletedFriend", SortName: "deleted"}); err != nil {
			t.Fatal(err)
		}
		aliceURI := uri.FormatIdentityURI(string(ch1.ID), model.IdentityKindContact, "u1")
		if _, err := store.UpsertIdentityNote(ctx, aliceURI, "TopSecretMargin50", model.IdentityNoteSourceHuman); err != nil {
			t.Fatal(err)
		}
		delURI := uri.FormatIdentityURI(string(ch1.ID), model.IdentityKindContact, "u_del")
		if _, err := store.UpsertIdentityNote(ctx, delURI, "Retained archive note", model.IdentityNoteSourceHuman); err != nil {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(ctx).Where("channel_id = ? AND id = ?", ch1.ID, "u_del").Delete(&model.Contact{}).Error; err != nil {
			t.Fatal(err)
		}

		principals := map[string]*auth.Principal{
			"admin-key": {Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true},
			"scoped-ch1": {
				Subject:            "key_ch1",
				Kind:               auth.APIKey,
				APIKeyID:           "key_ch1",
				ChannelPermissions: []base.ChannelPermission{{ChannelID: string(ch1.ID), ReadOnly: true}},
			},
			"scoped-empty": {
				Subject:  "key_empty",
				Kind:     auth.APIKey,
				APIKeyID: "key_empty",
			},
			"instance-link": {
				Subject:            "mo_peer",
				Kind:               auth.InstanceLink,
				ChannelPermissions: []base.ChannelPermission{{ChannelID: string(ch1.ID), ReadOnly: true}},
			},
		}

		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "dir-test"}, "", auth.Verifiers{
			Bearer: func(_ context.Context, token string) (*auth.Principal, error) {
				if p, ok := principals[token]; ok {
					return p, nil
				}
				return nil, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}

		svc := &Service{
			engine:      gin.New(),
			auth:        authentication,
			callTimeout: 5 * time.Second,
			channels:    routeScopeChannels{},
			entities:    entityservice.New(store),
		}
		svc.initRouter()

		doReq := func(token, path string) *httptest.ResponseRecorder {
			t.Helper()
			req := httptest.NewRequest(http.MethodGet, path, nil)
			if token != "" {
				req.Header.Set("Authorization", "Bearer "+token)
			}
			rec := httptest.NewRecorder()
			svc.engine.ServeHTTP(rec, req)
			return rec
		}

		rec := doReq("admin-key", "/api/v1/directory")
		if rec.Code != http.StatusOK {
			t.Fatalf("admin GET /api/v1/directory = %d %s", rec.Code, rec.Body.String())
		}
		var adminResp struct {
			Data DirectoryResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &adminResp); err != nil {
			t.Fatal(err)
		}
		if len(adminResp.Data.Items) != 3 {
			t.Fatalf("admin items = %+v, want 3", adminResp.Data.Items)
		}
		if len(adminResp.Data.Coverage.ExcludedChannels) != 1 ||
			adminResp.Data.Coverage.ExcludedChannels[0].ChannelID != string(remoteChID) ||
			adminResp.Data.Coverage.ExcludedChannels[0].Reason != model.DirectoryExcludedReasonRemote {
			t.Fatalf("admin excludedChannels = %+v", adminResp.Data.Coverage.ExcludedChannels)
		}
		if !strings.Contains(rec.Body.String(), "TopSecretMargin50") {
			t.Fatalf("admin response missing notePreview: %s", rec.Body.String())
		}
		var sawOrphan bool
		for _, item := range adminResp.Data.Items {
			if item.IdentityURI == delURI && item.Orphaned && item.Name == "DeletedFriend" {
				sawOrphan = true
			}
		}
		if !sawOrphan {
			t.Fatalf("admin response missing orphaned identity with last_name: %+v", adminResp.Data.Items)
		}

		rec = doReq("admin-key", "/api/v1/directory?keyword=TopSecretMargin50")
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"sourceID":"u1"`) {
			t.Fatalf("admin note keyword = %d %s", rec.Code, rec.Body.String())
		}

		rec = doReq("scoped-ch1", "/api/v1/directory")
		if rec.Code != http.StatusOK {
			t.Fatalf("scoped-ch1 GET = %d %s", rec.Code, rec.Body.String())
		}
		var scopedResp struct {
			Data DirectoryResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &scopedResp); err != nil {
			t.Fatal(err)
		}
		if len(scopedResp.Data.Items) != 1 || scopedResp.Data.Items[0].SourceID != "u1" {
			t.Fatalf("scoped-ch1 items = %+v, want [u1]", scopedResp.Data.Items)
		}
		for _, item := range scopedResp.Data.Items {
			if item.ChannelID != string(ch1.ID) {
				t.Fatalf("scoped-ch1 leaked channel %s", item.ChannelID)
			}
			if item.NotePreview != "" {
				t.Fatalf("scoped-ch1 leaked notePreview: %+v", item)
			}
		}
		if len(scopedResp.Data.Coverage.ExcludedChannels) != 0 {
			t.Fatalf("scoped-ch1 leaked unauthorized remote channel: %+v", scopedResp.Data.Coverage.ExcludedChannels)
		}
		if strings.Contains(rec.Body.String(), "TopSecretMargin50") || strings.Contains(rec.Body.String(), "notePreview") {
			t.Fatalf("scoped-ch1 response leaked note field: %s", rec.Body.String())
		}

		rec = doReq("scoped-ch1", "/api/v1/directory?keyword=TopSecretMargin50")
		if rec.Code != http.StatusOK {
			t.Fatalf("scoped-ch1 note keyword = %d %s", rec.Code, rec.Body.String())
		}
		var scopedNoteResp struct {
			Data DirectoryResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &scopedNoteResp); err != nil {
			t.Fatal(err)
		}
		if len(scopedNoteResp.Data.Items) != 0 {
			t.Fatalf("scoped-ch1 matched identity note: %+v", scopedNoteResp.Data.Items)
		}

		rec = doReq("scoped-ch1", "/api/v1/directory?channelID="+string(ch2.ID))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("scoped-ch1 unauthorized channelID = %d, want 403", rec.Code)
		}

		rec = doReq("scoped-empty", "/api/v1/directory")
		if rec.Code != http.StatusOK {
			t.Fatalf("scoped-empty = %d %s", rec.Code, rec.Body.String())
		}
		var emptyResp struct {
			Data DirectoryResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &emptyResp); err != nil {
			t.Fatal(err)
		}
		if len(emptyResp.Data.Items) != 0 || len(emptyResp.Data.Coverage.ExcludedChannels) != 0 {
			t.Fatalf("scoped-empty got non-empty: %+v", emptyResp.Data)
		}

		rec = doReq("instance-link", "/api/v1/directory")
		if rec.Code != http.StatusForbidden {
			t.Fatalf("instance-link GET /api/v1/directory = %d, want 403 (%s)", rec.Code, rec.Body.String())
		}

		rec = doReq("admin-key", "/api/v1/directory?limit=1")
		if rec.Code != http.StatusOK {
			t.Fatalf("page 1 = %d %s", rec.Code, rec.Body.String())
		}
		var p1 struct {
			Data DirectoryResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &p1); err != nil {
			t.Fatal(err)
		}
		if len(p1.Data.Items) != 1 || !p1.Data.Pagination.HasMoreAfter || p1.Data.Pagination.AfterCursor == nil {
			t.Fatalf("page 1 pagination unexpected: %+v", p1.Data)
		}
		rec = doReq("admin-key", "/api/v1/directory?limit=1&after="+*p1.Data.Pagination.AfterCursor)
		if rec.Code != http.StatusOK {
			t.Fatalf("page 2 = %d %s", rec.Code, rec.Body.String())
		}
		var p2 struct {
			Data DirectoryResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &p2); err != nil {
			t.Fatal(err)
		}
		if len(p2.Data.Items) != 1 || !p2.Data.Pagination.HasMoreBefore || !p2.Data.Pagination.HasMoreAfter || p2.Data.Items[0].SourceID == p1.Data.Items[0].SourceID {
			t.Fatalf("page 2 unexpected: %+v", p2.Data)
		}
	})
}
