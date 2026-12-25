package http

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

func TestMessageSearchHTTPAuthMatrixAndLinkHandlerAC4(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		chSvc, err := channel.New(10, channel.ToolConfig{Timeout: 5 * time.Second, TimeoutMax: 10 * time.Second}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = chSvc.Close() })
		if err := chSvc.Start(ctx); err != nil {
			t.Fatal(err)
		}
		backupHome := t.TempDir()
		ch1, err := store.EnsureChannel(ctx, "discord", "http-search-ch1")
		if err != nil {
			t.Fatal(err)
		}
		ch2, err := store.EnsureChannel(ctx, "feishu", "http-search-ch2")
		if err != nil {
			t.Fatal(err)
		}
		emptyArr, err := sqltype.EncodeJSON([]base.Media{})
		if err != nil {
			t.Fatal(err)
		}
		t0 := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
		seedHTTPBackup(t, backupHome, ch1.ID, []model.Message{
			{ChannelID: ch1.ID, SessionID: "room/1", ID: "m:1", SenderID: "u1", Time: t0.Add(1 * time.Minute), Type: "text", Content: "违约金ch1_1", Media: emptyArr, Mentions: emptyArr},
			{ChannelID: ch1.ID, SessionID: "room/1", ID: "m:2", SenderID: "u1", Time: t0.Add(2 * time.Minute), Type: "text", Content: "违约金ch1_2", Media: emptyArr, Mentions: emptyArr},
		})
		seedHTTPBackup(t, backupHome, ch2.ID, []model.Message{
			{ChannelID: ch2.ID, SessionID: "room/2", ID: "m:3", SenderID: "u2", Time: t0.Add(3 * time.Minute), Type: "text", Content: "违约金ch2_1", Media: emptyArr, Mentions: emptyArr},
		})
		if err := chSvc.StartBackups(ctx, backupHome, nil); err != nil {
			t.Fatal(err)
		}

		principals := map[string]*auth.Principal{
			"admin-tok": {Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true},
			"scoped-key": auth.NewAPIKeyPrincipal(auth.APIKeyGrant{
				ID:                 "key_scoped",
				ChannelPermissions: []base.ChannelPermission{{ChannelID: string(ch1.ID), ReadOnly: true}},
			}),
			"link-peer": {
				Subject:            "link_peer",
				Kind:               auth.InstanceLink,
				ChannelPermissions: []base.ChannelPermission{{ChannelID: string(ch1.ID), ReadOnly: true}},
			},
		}
		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "search-http-fixture"}, "", auth.Verifiers{
			Bearer: func(_ context.Context, token string) (*auth.Principal, error) {
				if p, ok := principals[token]; ok {
					return p, nil
				}
				return nil, errors.ErrUnauthenticated
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		s := &Service{
			logs:        &xlog.Loggers{},
			auth:        authentication,
			channels:    chSvc,
			callTimeout: 10 * time.Second,
		}
		s.engine = gin.New()
		s.initAPIRouter()

		do := func(token, method, path, body string, want int) *httptest.ResponseRecorder {
			t.Helper()
			var r *http.Request
			if body != "" {
				r = httptest.NewRequest(method, path, bytes.NewBufferString(body))
				r.Header.Set("Content-Type", "application/json")
			} else {
				r = httptest.NewRequest(method, path, nil)
			}
			if token != "" {
				r.Header.Set("Authorization", "Bearer "+token)
			}
			rec := httptest.NewRecorder()
			s.engine.ServeHTTP(rec, r)
			if rec.Code != want {
				t.Fatalf("%s %s (token=%q): status=%d body=%s, want %d", method, path, token, rec.Code, rec.Body.String(), want)
			}
			return rec
		}

		do("", http.MethodPost, "/api/v1/messages/search", `{"keyword":"违约金"}`, http.StatusUnauthorized)
		do("link-peer", http.MethodPost, "/api/v1/messages/search", `{"keyword":"违约金"}`, http.StatusForbidden)
		do("admin-tok", http.MethodPost, "/api/v1/messages/search", `{"keyword":""}`, http.StatusBadRequest)
		do("admin-tok", http.MethodPost, "/api/v1/messages/search", `{"keyword":"违约金","subsessionID":"sub1"}`, http.StatusBadRequest)

		adminRec := do("admin-tok", http.MethodPost, "/api/v1/messages/search", `{"keyword":"违约金"}`, http.StatusOK)
		var adminEnv struct {
			Data MessageSearchResp `json:"data"`
		}
		if err := json.Unmarshal(adminRec.Body.Bytes(), &adminEnv); err != nil {
			t.Fatal(err)
		}
		if len(adminEnv.Data.Groups) != 2 || len(adminEnv.Data.Coverage.BackupSearchedChannels) != 2 {
			t.Fatalf("admin global search = %+v", adminEnv.Data)
		}

		scopedRec := do("scoped-key", http.MethodPost, "/api/v1/messages/search", `{"keyword":"违约金","limit":1}`, http.StatusOK)
		var scopedEnv struct {
			Data MessageSearchResp `json:"data"`
		}
		if err := json.Unmarshal(scopedRec.Body.Bytes(), &scopedEnv); err != nil {
			t.Fatal(err)
		}
		if len(scopedEnv.Data.Groups) != 1 || scopedEnv.Data.Groups[0].ChannelID != string(ch1.ID) || !slices.Equal(scopedEnv.Data.Coverage.BackupSearchedChannels, []string{string(ch1.ID)}) {
			t.Fatalf("scoped key global search = %+v", scopedEnv.Data)
		}
		gotItem := scopedEnv.Data.Groups[0].Items[0]
		wantURI := uri.FormatMessageURI(string(ch1.ID), "room/1", "m:2")
		if gotItem.ID != "m:2" || gotItem.URI != wantURI {
			t.Fatalf("scoped item = %+v, want m:2 with URI %s", gotItem, wantURI)
		}
		if !scopedEnv.Data.Groups[0].Pagination.HasMore || scopedEnv.Data.Groups[0].Pagination.AfterCursor == "" {
			t.Fatalf("expected pagination cursor on page 1: %+v", scopedEnv.Data.Groups[0].Pagination)
		}

		page2Body, _ := json.Marshal(map[string]any{
			"keyword": "违约金",
			"limit":   1,
			"cursor": map[string]any{
				"channelID": string(ch1.ID),
				"mode":      "backup",
				"after":     scopedEnv.Data.Groups[0].Pagination.AfterCursor,
			},
		})
		page2Rec := do("scoped-key", http.MethodPost, "/api/v1/messages/search", string(page2Body), http.StatusOK)
		var page2Env struct {
			Data MessageSearchResp `json:"data"`
		}
		if err := json.Unmarshal(page2Rec.Body.Bytes(), &page2Env); err != nil {
			t.Fatal(err)
		}
		if len(page2Env.Data.Groups) != 1 || len(page2Env.Data.Groups[0].Items) != 1 || page2Env.Data.Groups[0].Items[0].ID != "m:1" || page2Env.Data.Groups[0].Pagination.HasMore {
			t.Fatalf("scoped page 2 = %+v", page2Env.Data)
		}

		ch2Body, _ := json.Marshal(map[string]any{"keyword": "违约金", "channelIDs": []string{string(ch2.ID)}})
		do("scoped-key", http.MethodPost, "/api/v1/messages/search", string(ch2Body), http.StatusForbidden)
		do("scoped-key", http.MethodGet, "/api/v1/channels/"+string(ch2.ID)+"/messages/search?keyword="+url.QueryEscape("违约金"), "", http.StatusForbidden)

		singleRec := do("scoped-key", http.MethodGet, "/api/v1/channels/"+string(ch1.ID)+"/messages/search?keyword="+url.QueryEscape("违约金"), "", http.StatusOK)
		if singleRec.Header().Get("X-Morning-Source") != "backup" {
			t.Fatalf("expected X-Morning-Source: backup, got %q", singleRec.Header().Get("X-Morning-Source"))
		}

		linkReq := httptest.NewRequest(http.MethodGet, "/api/v1/channels/"+string(ch1.ID)+"/messages/search?keyword="+url.QueryEscape("违约金"), nil)
		linkReq = linkReq.WithContext(auth.WithPrincipal(linkReq.Context(), principals["link-peer"]))
		linkRec := httptest.NewRecorder()
		s.LinkHandler().ServeHTTP(linkRec, linkReq)
		if linkRec.Code != http.StatusOK {
			t.Fatalf("LinkHandler single-channel search = %d body=%s, want 200", linkRec.Code, linkRec.Body.String())
		}
		var linkEnv struct {
			Data MessageSearchResp `json:"data"`
		}
		if err := json.Unmarshal(linkRec.Body.Bytes(), &linkEnv); err != nil {
			t.Fatal(err)
		}
		if len(linkEnv.Data.Groups) != 1 || len(linkEnv.Data.Groups[0].Items) != 2 {
			t.Fatalf("LinkHandler search result = %+v", linkEnv.Data)
		}

		unsharedLinkReq := httptest.NewRequest(http.MethodGet, "/api/v1/channels/"+string(ch2.ID)+"/messages/search?keyword="+url.QueryEscape("违约金"), nil)
		unsharedLinkReq = unsharedLinkReq.WithContext(auth.WithPrincipal(unsharedLinkReq.Context(), principals["link-peer"]))
		unsharedLinkRec := httptest.NewRecorder()
		s.LinkHandler().ServeHTTP(unsharedLinkRec, unsharedLinkReq)
		if unsharedLinkRec.Code != http.StatusForbidden {
			t.Fatalf("LinkHandler unshared channel = %d, want 403", unsharedLinkRec.Code)
		}

		if err := chSvc.DeleteMessageBackup(ctx, ch1.ID); err != nil {
			t.Fatal(err)
		}
		do("scoped-key", http.MethodPost, "/api/v1/messages/search", string(page2Body), http.StatusConflict)
	})
}

func seedHTTPBackup(t *testing.T, home string, chID base.ChannelID, rows []model.Message) {
	t.Helper()
	dbDir := filepath.Join(home, "backup", string(chID), "db")
	if err := os.MkdirAll(dbDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := database.DefaultConfig(database.SQLite)
	cfg.SQLite.Path = filepath.Join(dbDir, "backup.db")
	h, err := database.Open(t.Context(), cfg, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close() }()
	if err := db.InitBackup(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if err := db.SaveBackupEvent(t.Context(), h, row, false); err != nil {
			t.Fatal(err)
		}
	}
}
