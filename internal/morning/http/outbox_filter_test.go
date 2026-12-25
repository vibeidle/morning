package http

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	outboxservice "github.com/vibeidle/morning/internal/morning/service/outbox"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// TestOutboxHTTPFilterQueryAndRequested verifies GET /api/v1/outbox?q=...&requested=...
// across SQLite and PostgreSQL 18:
//   - requested=send / requested=draft filtering; invalid requested returns 400
//   - q case-insensitive substring matching on name, reason, id, target session_id, and owning bots.name
//   - q properly escapes SQL LIKE wildcards %, _, and \
//   - q exceeding 200 bytes returns 400
func TestOutboxHTTPFilterQueryAndRequested(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "discord", "dc-filter-test")
		if err != nil {
			t.Fatal(err)
		}
		now := sqltype.NormalizeTime(time.Now())
		bot := &model.Bot{
			ID:        base.NewBotID(),
			Slug:      "ops-oncall",
			Name:      "OpsOncallResponder",
			Enabled:   true,
			CreatedAt: now,
			UpdatedAt: now,
		}
		if err := store.CreateBot(ctx, bot); err != nil {
			t.Fatal(err)
		}

		outboxSvc := outboxservice.New(store, onlineTestChannelCaller{online: map[base.ChannelID]bool{ch.ID: true}}, 5*time.Second, nil)
		svc := &Service{outbox: outboxSvc, accounts: &stubAccountService{}, callTimeout: 5 * time.Second}
		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "test_session"}, "", auth.Verifiers{Bearer: func(context.Context, string) (*auth.Principal, error) {
			return &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}, nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		router := gin.New()
		api := router.Group("/api/v1", authentication.Middleware())
		svc.initOutboxRouter(api)

		futureAt := time.Now().UTC().Add(2 * time.Hour)
		sendTask, err := outboxSvc.CreateTask(ctx, model.OutboxDraft{
			Name:        "Weekly Digest Alpha",
			Targets:     []model.OutboxTarget{{ChannelID: string(ch.ID), SessionID: "room-alpha-99"}},
			Candidates:  []model.OutboxCandidateDraft{{Contents: []model.OutboxContentItem{{Type: base.MessageTypeText, Content: "hello"}}}},
			Requested:   model.OutboxRequestedSend,
			Reason:      "auto-send digest",
			AuthorKind:  model.OutboxAuthorRun,
			AuthorID:    string(base.NewRunID()),
			BotID:       string(bot.ID),
			Authorized:  true,
			ScheduledAt: &futureAt,
			Subject:     auth.LocalAdmin,
		})
		if err != nil {
			t.Fatal(err)
		}

		draftTask, err := outboxSvc.CreateTask(ctx, model.OutboxDraft{
			Name:       "Discount 50% Promo_V2 \\Special",
			Targets:    []model.OutboxTarget{{ChannelID: string(ch.ID), SessionID: "room-beta-target"}},
			Candidates: []model.OutboxCandidateDraft{{Contents: []model.OutboxContentItem{{Type: base.MessageTypeText, Content: "draft"}}}},
			Requested:  model.OutboxRequestedDraft,
			Reason:     "HumanReviewNeeded",
			AuthorKind: model.OutboxAuthorPrincipal,
			AuthorID:   auth.LocalAdmin,
			Authorized: true,
			Subject:    auth.LocalAdmin,
		})
		if err != nil {
			t.Fatal(err)
		}

		query := func(params url.Values) (int, OutboxListResp) {
			t.Helper()
			u := "/api/v1/outbox"
			if len(params) > 0 {
				u += "?" + params.Encode()
			}
			req := httptest.NewRequest(http.MethodGet, u, nil)
			req.Header.Set("Authorization", "Bearer test")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			var env struct {
				Data OutboxListResp `json:"data"`
			}
			if w.Code == http.StatusOK {
				if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
					t.Fatalf("unmarshal %s: %v (body=%s)", u, err, w.Body.String())
				}
			}
			return w.Code, env.Data
		}

		code, res := query(url.Values{"requested": {"send"}})
		if code != http.StatusOK || res.Total != 1 || len(res.Items) != 1 || res.Items[0].ID != sendTask.ID {
			t.Fatalf("requested=send got code=%d total=%d items=%+v", code, res.Total, res.Items)
		}
		code, res = query(url.Values{"requested": {"draft"}})
		if code != http.StatusOK || res.Total != 1 || len(res.Items) != 1 || res.Items[0].ID != draftTask.ID {
			t.Fatalf("requested=draft got code=%d total=%d items=%+v", code, res.Total, res.Items)
		}
		if code, _ := query(url.Values{"requested": {"auto"}}); code != http.StatusBadRequest {
			t.Fatalf("requested=auto status=%d, want 400", code)
		}
		if code, _ := query(url.Values{"q": {strings.Repeat("x", 201)}}); code != http.StatusBadRequest {
			t.Fatalf("q(201B) status=%d, want 400", code)
		}

		for _, tc := range []struct {
			label  string
			q      string
			wantID string
		}{
			{"name", "weekly digest", sendTask.ID},
			{"reason", "humanreviewneeded", draftTask.ID},
			{"id", strings.ToUpper(sendTask.ID), sendTask.ID},
			{"target_session_id", "ROOM-BETA-TARGET", draftTask.ID},
			{"bot_name", "opsoncallresponder", sendTask.ID},
			{"literal_percent", "50%", draftTask.ID},
			{"literal_underscore", "promo_v2", draftTask.ID},
			{"literal_backslash", `\special`, draftTask.ID},
		} {
			code, res := query(url.Values{"q": {tc.q}})
			if code != http.StatusOK || res.Total != 1 || len(res.Items) != 1 || res.Items[0].ID != tc.wantID {
				t.Fatalf("q[%s]=%q got code=%d total=%d items=%+v, want [%s]", tc.label, tc.q, code, res.Total, res.Items, tc.wantID)
			}
		}

		code, res = query(url.Values{"q": {"%"}})
		if code != http.StatusOK || res.Total != 1 || len(res.Items) != 1 || res.Items[0].ID != draftTask.ID {
			t.Fatalf("q=%% wildcard escaped improperly: code=%d total=%d items=%+v", code, res.Total, res.Items)
		}
		code, res = query(url.Values{"q": {"Digest_Alpha"}})
		if code != http.StatusOK || res.Total != 0 || len(res.Items) != 0 {
			t.Fatalf("q=Digest_Alpha wildcard escaped improperly: code=%d total=%d items=%+v", code, res.Total, res.Items)
		}
	})
}

func TestOutboxHTTPFilterWaveAFixM9M10(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "discord", "dc-m9-m10")
		if err != nil {
			t.Fatal(err)
		}
		now := sqltype.NormalizeTime(time.Now())
		bot := &model.Bot{
			ID:        base.NewBotID(),
			Slug:      "ete-bot",
			Name:      "Bot ÉTÉ Réponse",
			Enabled:   true,
			CreatedAt: now,
			UpdatedAt: now,
		}
		if err := store.CreateBot(ctx, bot); err != nil {
			t.Fatal(err)
		}

		outboxSvc := outboxservice.New(store, onlineTestChannelCaller{online: map[base.ChannelID]bool{ch.ID: true}}, 5*time.Second, nil)
		svc := &Service{outbox: outboxSvc, accounts: &stubAccountService{}, callTimeout: 5 * time.Second}
		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "test_session"}, "", auth.Verifiers{Bearer: func(context.Context, string) (*auth.Principal, error) {
			return &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}, nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		router := gin.New()
		api := router.Group("/api/v1", authentication.Middleware())
		svc.initOutboxRouter(api)

		futureAt := time.Now().UTC().Add(2 * time.Hour)
		eteTask, err := outboxSvc.CreateTask(ctx, model.OutboxDraft{
			Name:        "Campagne ÉTÉ 2026",
			Targets:     []model.OutboxTarget{{ChannelID: string(ch.ID), SessionID: "salon-été-01"}},
			Candidates:  []model.OutboxCandidateDraft{{Contents: []model.OutboxContentItem{{Type: base.MessageTypeText, Content: "bonjour"}}}},
			Requested:   model.OutboxRequestedSend,
			Reason:      "Résumé ÉTÉ 50%_\\x",
			AuthorKind:  model.OutboxAuthorRun,
			AuthorID:    string(base.NewRunID()),
			BotID:       string(bot.ID),
			Authorized:  true,
			ScheduledAt: &futureAt,
			Subject:     auth.LocalAdmin,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := outboxSvc.CreateTask(ctx, model.OutboxDraft{
			Name:       "Winter Plain",
			Targets:    []model.OutboxTarget{{ChannelID: string(ch.ID), SessionID: "room-winter"}},
			Candidates: []model.OutboxCandidateDraft{{Contents: []model.OutboxContentItem{{Type: base.MessageTypeText, Content: "hi"}}}},
			Requested:  model.OutboxRequestedDraft,
			Reason:     "plain draft",
			AuthorKind: model.OutboxAuthorPrincipal,
			AuthorID:   auth.LocalAdmin,
			Authorized: true,
			Subject:    auth.LocalAdmin,
		}); err != nil {
			t.Fatal(err)
		}

		rawQuery := func(rawURL string) (int, OutboxListResp) {
			t.Helper()
			req := httptest.NewRequest(http.MethodGet, rawURL, nil)
			req.Header.Set("Authorization", "Bearer test")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			var env struct {
				Data OutboxListResp `json:"data"`
			}
			if w.Code == http.StatusOK {
				if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
					t.Fatalf("unmarshal %s: %v (body=%s)", rawURL, err, w.Body.String())
				}
			}
			return w.Code, env.Data
		}

		for _, qVal := range []string{"ÉTÉ", "été", "Été", "RÉSUMÉ", "résumé", "RÉPONSE", "réponse", "SALON-ÉTÉ-01", "50%_\\x"} {
			code, res := rawQuery("/api/v1/outbox?q=" + url.QueryEscape(qVal))
			if code != http.StatusOK || res.Total != 1 || len(res.Items) != 1 || res.Items[0].ID != eteTask.ID {
				t.Fatalf("M9 q=%q got code=%d total=%d items=%+v, want [%s]", qVal, code, res.Total, res.Items, eteTask.ID)
			}
		}

		for _, bad := range []string{"/api/v1/outbox?requested=%20send%20", "/api/v1/outbox?requested=%20", "/api/v1/outbox?requested=auto"} {
			if code, _ := rawQuery(bad); code != http.StatusBadRequest {
				t.Fatalf("M10 %s got status=%d, want 400", bad, code)
			}
		}
		for _, okURL := range []string{"/api/v1/outbox", "/api/v1/outbox?requested="} {
			if code, res := rawQuery(okURL); code != http.StatusOK || res.Total != 2 {
				t.Fatalf("M10 %s got status=%d total=%d, want 200 total=2", okURL, code, res.Total)
			}
		}
	})
}

// TestOutboxHTTPListContentPreview verifies M8: GET /api/v1/outbox returns concise contentPreview
// strings for unnamed sends to the same target, truncating long text to <= 120 runes, preferring
// selectedCandidate/authorChoice, and falling back cleanly for media-only candidates.
func TestOutboxHTTPListContentPreview(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "discord", "dc-preview-test")
		if err != nil {
			t.Fatal(err)
		}

		outboxSvc := outboxservice.New(store, onlineTestChannelCaller{online: map[base.ChannelID]bool{ch.ID: true}}, 5*time.Second, nil)
		svc := &Service{outbox: outboxSvc, accounts: &stubAccountService{}, callTimeout: 5 * time.Second}
		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "test_session"}, "", auth.Verifiers{Bearer: func(context.Context, string) (*auth.Principal, error) {
			return &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin, Admin: true}, nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		router := gin.New()
		api := router.Group("/api/v1", authentication.Middleware())
		svc.initOutboxRouter(api)

		taskA, err := outboxSvc.CreateTask(ctx, model.OutboxDraft{
			Name:       "",
			Targets:    []model.OutboxTarget{{ChannelID: string(ch.ID), SessionID: "room-same"}},
			Candidates: []model.OutboxCandidateDraft{{Contents: []model.OutboxContentItem{{Type: base.MessageTypeText, Content: "  第一条通知：\n明天上午十点开会  "}}}},
			Requested:  model.OutboxRequestedDraft,
			AuthorKind: model.OutboxAuthorPrincipal,
			AuthorID:   auth.LocalAdmin,
			Authorized: true,
			Subject:    auth.LocalAdmin,
		})
		if err != nil {
			t.Fatal(err)
		}

		longText := strings.Repeat("重要通知内容", 30)
		choice := int64(1)
		taskB, err := outboxSvc.CreateTask(ctx, model.OutboxDraft{
			Name:    "",
			Targets: []model.OutboxTarget{{ChannelID: string(ch.ID), SessionID: "room-same"}},
			Candidates: []model.OutboxCandidateDraft{
				{Contents: []model.OutboxContentItem{{Type: base.MessageTypeText, Content: "fallback candidate 0"}}},
				{Contents: []model.OutboxContentItem{{Type: base.MessageTypeText, Content: longText}}},
			},
			AuthorChoice: &choice,
			Requested:    model.OutboxRequestedDraft,
			AuthorKind:   model.OutboxAuthorPrincipal,
			AuthorID:     auth.LocalAdmin,
			Authorized:   true,
			Subject:      auth.LocalAdmin,
		})
		if err != nil {
			t.Fatal(err)
		}

		taskMedia, err := outboxSvc.CreateTask(ctx, model.OutboxDraft{
			Name:    "",
			Targets: []model.OutboxTarget{{ChannelID: string(ch.ID), SessionID: "room-same"}},
			Candidates: []model.OutboxCandidateDraft{{
				Contents: []model.OutboxContentItem{{
					Type:    base.MessageTypeFile,
					Content: "https://example.com/report.pdf",
					Media:   []base.Media{{URL: "https://example.com/report.pdf", Type: base.MessageTypeFile, Name: "Q4-Report.pdf"}},
				}},
			}},
			Requested:  model.OutboxRequestedDraft,
			AuthorKind: model.OutboxAuthorPrincipal,
			AuthorID:   auth.LocalAdmin,
			Authorized: true,
			Subject:    auth.LocalAdmin,
		})
		if err != nil {
			t.Fatal(err)
		}

		req := httptest.NewRequest(http.MethodGet, "/api/v1/outbox", nil)
		req.Header.Set("Authorization", "Bearer test")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/outbox status=%d body=%s", w.Code, w.Body.String())
		}
		var env struct {
			Data OutboxListResp `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		byID := map[string]OutboxTaskResp{}
		for _, item := range env.Data.Items {
			byID[item.ID] = item
		}
		if got := byID[taskA.ID].ContentPreview; got != "第一条通知： 明天上午十点开会" {
			t.Fatalf("taskA ContentPreview=%q, want single-line collapsed snippet", got)
		}
		gotB := byID[taskB.ID].ContentPreview
		if !strings.HasPrefix(gotB, "重要通知内容") || !strings.HasSuffix(gotB, "…") || utf8.RuneCountInString(gotB) > 120 {
			t.Fatalf("taskB ContentPreview=%q (runes=%d), want truncated <=120 runes from authorChoice candidate", gotB, utf8.RuneCountInString(gotB))
		}
		if got := byID[taskMedia.ID].ContentPreview; got != "[file] Q4-Report.pdf" {
			t.Fatalf("taskMedia ContentPreview=%q, want '[file] Q4-Report.pdf'", got)
		}

		detailReq := httptest.NewRequest(http.MethodGet, "/api/v1/outbox/"+taskA.ID, nil)
		detailReq.Header.Set("Authorization", "Bearer test")
		dw := httptest.NewRecorder()
		router.ServeHTTP(dw, detailReq)
		if dw.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/outbox/%s status=%d", taskA.ID, dw.Code)
		}
		var detailEnv struct {
			Data OutboxTaskResp `json:"data"`
		}
		if err := json.Unmarshal(dw.Body.Bytes(), &detailEnv); err != nil {
			t.Fatalf("unmarshal detail: %v", err)
		}
		if detailEnv.Data.ContentPreview != "第一条通知： 明天上午十点开会" {
			t.Fatalf("detail ContentPreview=%q, want '第一条通知： 明天上午十点开会'", detailEnv.Data.ContentPreview)
		}
	})
}
