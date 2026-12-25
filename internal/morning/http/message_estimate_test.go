package http

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/morningcli/integration/testsource"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	sdk "github.com/vibeidle/morning/pkg/channel"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/database"
)

func fullMessageRouter(s *Service) *gin.Engine {
	router := gin.New()
	router.UseRawPath = true
	router.UnescapePathValues = false
	router.Use(func(c *gin.Context) {
		if auth.FromContext(c.Request.Context()) == nil {
			c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin}))
		}
		c.Next()
	})
	group := router.Group("/api/v1/channels/:channelID")
	s.initMessageRouter(group)
	return router
}

func TestMessageSourceBackupOnline(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := model.WithToolCaller(t.Context(), "internal", "source-backup-test")
		channels, err := channelservice.New(4, channelservice.ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 1000}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { channels.Close() })
		home := t.TempDir()
		if err := channels.StartBackups(ctx, home, nil); err != nil {
			t.Fatal(err)
		}
		source := keywordSource{queries: make(chan url.Values, 8)}
		var id base.ChannelID
		_ = channeltest.Connect(t, channels, source, func(_ context.Context, row model.Channel) (model.Channel, error) { id = row.ID; return row, nil })
		router := fullMessageRouter(&Service{channels: channels})

		wMissing := httptest.NewRecorder()
		router.ServeHTTP(wMissing, httptest.NewRequestWithContext(ctx, "GET", "/api/v1/channels/"+string(id)+"/sessions/s/messages?source=backup&keyword=Needle", nil))
		if wMissing.Code != http.StatusNotFound {
			t.Fatalf("missing backup expected 404, got %d %s", wMissing.Code, wMissing.Body)
		}

		wInvalid := httptest.NewRecorder()
		router.ServeHTTP(wInvalid, httptest.NewRequestWithContext(ctx, "GET", "/api/v1/channels/"+string(id)+"/sessions/s/messages?source=invalid", nil))
		if wInvalid.Code != http.StatusBadRequest {
			t.Fatalf("invalid source expected 400, got %d %s", wInvalid.Code, wInvalid.Body)
		}

		if _, err := channels.UpdateMessageBackup(ctx, id, true); err != nil {
			t.Fatal(err)
		}
		cfg := database.DefaultConfig(database.SQLite)
		cfg.SQLite.Path = filepath.Join(home, "backup", string(id), "db", "backup.db")
		backup, err := database.Open(ctx, cfg, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { backup.Close() })
		for i, content := range []string{"Needle%_ hit", "other row"} {
			message := model.Message{ID: string(rune('a' + i)), ChannelID: id, SessionID: "s", Type: "text", Content: content, Time: time.Date(2026, 11, 20, 10, i, 0, 0, time.UTC)}
			if err := db.New(backup).SaveMessage(ctx, message); err != nil {
				t.Fatal(err)
			}
		}

		for _, path := range []string{
			"/api/v1/channels/" + string(id) + "/sessions/s/messages?source=backup&keyword=Needle%25_",
			"/api/v1/channels/" + string(id) + "/messages?sessionID=s&source=backup&keyword=Needle%25_",
		} {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", path, nil))
			var envelope SuccessResp[MessagesResp]
			if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
				t.Fatalf("%s: decode %v (%s)", path, err, w.Body)
			}
			if w.Code != http.StatusOK || envelope.Code != "ok" || w.Header().Get("X-Morning-Source") != "backup" || len(envelope.Data.Items) != 1 || envelope.Data.Items[0].ID != "a" {
				t.Fatalf("%s: got %d header=%q body=%s", path, w.Code, w.Header().Get("X-Morning-Source"), w.Body)
			}
		}

		select {
		case args := <-source.queries:
			t.Fatalf("source=backup unexpectedly hit online source: %v", args)
		default:
		}
	})
}

func TestMessageEstimateHTTP(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := model.WithToolCaller(t.Context(), "internal", "estimate-http-test")
		channels, err := channelservice.New(4, channelservice.ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 1000}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { channels.Close() })
		home := t.TempDir()
		if err := channels.StartBackups(ctx, home, nil); err != nil {
			t.Fatal(err)
		}
		router := fullMessageRouter(&Service{channels: channels})

		t.Run("online_declared", func(t *testing.T) {
			source := testsource.New()
			day1 := time.Date(2026, 9, 1, 10, 0, 0, 0, time.Local)
			day2 := time.Date(2026, 9, 2, 11, 0, 0, 0, time.Local)
			source.AppendMessages(
				channelmodel.Message{ID: "m1", SessionID: testsource.SessionID, Type: "text", Time: day1, Content: "hello"},
				channelmodel.Message{ID: "m2", SessionID: testsource.SessionID, Type: "image", Time: day2, Content: "img"},
			)
			peer, err := sdk.New(sdk.Config{MorningURL: "http://localhost", Info: channelmodel.Info{ChannelType: "mock", AccountID: "est-declared"}})
			if err != nil {
				t.Fatal(err)
			}
			if err := source.Register(peer); err != nil {
				t.Fatal(err)
			}
			channelID, _, connected := channeltest.StartPeer(t, t.Context(), channels, model.Channel{ChannelType: "mock", AccountID: "est-declared", Finger: "fixture-declared"}, &http.Server{Handler: peer})
			if err := <-connected; err != nil {
				t.Fatal(err)
			}

			escapedSession := url.PathEscape(testsource.SessionID)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", "/api/v1/channels/"+string(channelID)+"/sessions/"+escapedSession+"/messages/estimate?start=2026-09-01&end=2026-09-04&g=day", nil))
			if w.Code != http.StatusOK {
				t.Fatalf("estimate declared: %d %s", w.Code, w.Body)
			}
			if w.Header().Get("X-Morning-Source") != "" {
				t.Fatalf("unexpected backup header: %q", w.Header().Get("X-Morning-Source"))
			}
			var envelope struct {
				Code string `json:"code"`
				Data struct {
					Declared   bool   `json:"declared"`
					FromBackup bool   `json:"fromBackup"`
					G          string `json:"g"`
					Items      []struct {
						Messages int64 `json:"messages"`
					} `json:"items"`
				} `json:"data"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
				t.Fatal(err, w.Body.String())
			}
			if !envelope.Data.Declared || envelope.Data.FromBackup || envelope.Data.G != "day" || len(envelope.Data.Items) != 2 {
				t.Fatalf("unexpected online declared estimate: %+v (%s)", envelope.Data, w.Body)
			}

			wMsg := httptest.NewRecorder()
			router.ServeHTTP(wMsg, httptest.NewRequestWithContext(ctx, "GET", "/api/v1/channels/"+string(channelID)+"/sessions/"+escapedSession+"/messages/m1", nil))
			if wMsg.Code != http.StatusOK {
				t.Fatalf("sibling GET /messages/:messageID broke: %d %s", wMsg.Code, wMsg.Body)
			}

			wBad := httptest.NewRecorder()
			router.ServeHTTP(wBad, httptest.NewRequestWithContext(ctx, "GET", "/api/v1/channels/"+string(channelID)+"/sessions/"+escapedSession+"/messages/estimate?g=week", nil))
			if wBad.Code != http.StatusBadRequest {
				t.Fatalf("invalid granularity expected 400, got %d %s", wBad.Code, wBad.Body)
			}
		})

		t.Run("undeclared_and_backup_fallback", func(t *testing.T) {
			source := keywordSource{queries: make(chan url.Values, 4)}
			var id base.ChannelID
			_ = channeltest.Connect(t, channels, source, func(_ context.Context, row model.Channel) (model.Channel, error) { id = row.ID; return row, nil })

			wNone := httptest.NewRecorder()
			router.ServeHTTP(wNone, httptest.NewRequestWithContext(ctx, "GET", "/api/v1/channels/"+string(id)+"/sessions/s/messages/estimate?start=2026-11-01&end=2026-12-01&g=day", nil))
			if wNone.Code != http.StatusOK {
				t.Fatalf("undeclared without backup expected 200, got %d %s", wNone.Code, wNone.Body)
			}
			var noneEnv struct {
				Data struct {
					Declared   bool  `json:"declared"`
					FromBackup bool  `json:"fromBackup"`
					Items      []any `json:"items"`
				} `json:"data"`
			}
			if err := json.Unmarshal(wNone.Body.Bytes(), &noneEnv); err != nil {
				t.Fatal(err)
			}
			if noneEnv.Data.Declared || noneEnv.Data.FromBackup || noneEnv.Data.Items == nil || len(noneEnv.Data.Items) != 0 {
				t.Fatalf("expected {declared:false, items:[]}, got %s", wNone.Body)
			}

			if _, err := channels.UpdateMessageBackup(ctx, id, true); err != nil {
				t.Fatal(err)
			}
			cfg := database.DefaultConfig(database.SQLite)
			cfg.SQLite.Path = filepath.Join(home, "backup", string(id), "db", "backup.db")
			backup, err := database.Open(ctx, cfg, zerolog.Nop())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { backup.Close() })
			for _, msg := range []model.Message{
				{ID: "b1", ChannelID: id, SessionID: "s", Type: "text", Content: "hi", Time: time.Date(2026, 11, 5, 9, 0, 0, 0, time.Local)},
				{ID: "b2", ChannelID: id, SessionID: "s", Type: "text", Content: "there", Time: time.Date(2026, 11, 5, 14, 0, 0, 0, time.Local)},
				{ID: "b3", ChannelID: id, SessionID: "s", Type: "image", Content: "", Time: time.Date(2026, 11, 18, 12, 0, 0, 0, time.Local)},
			} {
				if err := db.New(backup).SaveMessage(ctx, msg); err != nil {
					t.Fatal(err)
				}
			}

			wBackup := httptest.NewRecorder()
			router.ServeHTTP(wBackup, httptest.NewRequestWithContext(ctx, "GET", "/api/v1/channels/"+string(id)+"/sessions/s/messages/estimate?start=2026-11-01&end=2026-12-01&g=day", nil))
			if wBackup.Code != http.StatusOK || wBackup.Header().Get("X-Morning-Source") != "backup" {
				t.Fatalf("backup fallback expected 200+backup header, got %d header=%q body=%s", wBackup.Code, wBackup.Header().Get("X-Morning-Source"), wBackup.Body)
			}
			var backupEnv struct {
				Data struct {
					Declared   bool   `json:"declared"`
					FromBackup bool   `json:"fromBackup"`
					G          string `json:"g"`
					Total      *struct {
						Messages  int64            `json:"messages"`
						TextBytes int64            `json:"textBytes"`
						Types     map[string]int64 `json:"types"`
					} `json:"total"`
					Items []struct {
						Messages int64 `json:"messages"`
					} `json:"items"`
				} `json:"data"`
			}
			if err := json.Unmarshal(wBackup.Body.Bytes(), &backupEnv); err != nil {
				t.Fatal(err)
			}
			if backupEnv.Data.Declared || !backupEnv.Data.FromBackup || backupEnv.Data.G != "day" || backupEnv.Data.Total == nil || backupEnv.Data.Total.Messages != 3 || backupEnv.Data.Total.TextBytes != 7 || len(backupEnv.Data.Items) != 2 || backupEnv.Data.Items[0].Messages != 2 || backupEnv.Data.Items[1].Messages != 1 {
				t.Fatalf("unexpected backup estimate: %+v (%s)", backupEnv.Data, wBackup.Body)
			}
		})
	})
}
