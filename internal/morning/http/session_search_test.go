package http

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

type searchSessionHandlerChannels struct {
	ChannelService
	channel        model.Channel
	searchSessions func(context.Context, base.ChannelID, string, int) (model.SessionSearchResult, error)
	getSession     func(context.Context, base.ChannelID, string) (model.Session, error)
}

func (f *searchSessionHandlerChannels) GetChannel(context.Context, string) (model.Channel, error) {
	return f.channel, nil
}

func (f *searchSessionHandlerChannels) SearchSessions(ctx context.Context, id base.ChannelID, q string, limit int) (model.SessionSearchResult, error) {
	return f.searchSessions(ctx, id, q, limit)
}

func (f *searchSessionHandlerChannels) GetSession(ctx context.Context, id base.ChannelID, key string) (model.Session, error) {
	return f.getSession(ctx, id, key)
}

func TestHandleSearchSessions(t *testing.T) {
	t.Parallel()
	chID := base.NewChannelID()
	var gotQ string
	var gotLimit int
	ts := time.Date(2026, 12, 30, 9, 30, 0, 0, time.UTC)
	total := int64(2)

	channels := &searchSessionHandlerChannels{
		channel: model.Channel{ID: chID, ChannelType: "wechat", AccountID: "acc"},
		searchSessions: func(_ context.Context, id base.ChannelID, q string, limit int) (model.SessionSearchResult, error) {
			if id != chID {
				t.Fatalf("unexpected channelID %s", id)
			}
			gotQ = q
			gotLimit = limit
			return model.SessionSearchResult{
				Items: []model.SessionSearchItem{
					{
						ID:              "room_1",
						Name:            "恒越交付群",
						Kind:            model.IdentityKindGroup,
						LastMessageTime: ts,
						Content:         "验收通过",
						Source:          model.SessionSearchSourceBackup,
					},
				},
				Total:   &total,
				HasMore: true,
			}, nil
		},
		getSession: func(_ context.Context, _ base.ChannelID, key string) (model.Session, error) {
			return model.Session{ID: key, ChannelID: chID, Name: "Direct Session"}, nil
		},
	}

	svc := &Service{channels: channels}
	buildRouter := func(principal *auth.Principal) *gin.Engine {
		router := gin.New()
		router.Use(func(c *gin.Context) {
			c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), principal))
			c.Next()
		})
		g := router.Group("/api/v1/channels/:channelID")
		svc.initMessageRouter(g)
		return router
	}

	adminRouter := buildRouter(&auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin})
	rec := httptest.NewRecorder()
	adminRouter.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/channels/"+string(chID)+"/sessions/search?q=恒越", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
	if gotQ != "恒越" || gotLimit != 50 {
		t.Fatalf("got q=%q limit=%d, want q=恒越 limit=50", gotQ, gotLimit)
	}
	var env struct {
		Code string            `json:"code"`
		Data SessionSearchResp `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if env.Code != "ok" || env.Data.ChannelID != string(chID) || len(env.Data.Items) != 1 || env.Data.Items[0].ID != "room_1" || env.Data.Items[0].Source != "backup" || !env.Data.HasMore || env.Data.Total == nil || *env.Data.Total != 2 {
		t.Fatalf("unexpected payload: %+v", env.Data)
	}

	recSession := httptest.NewRecorder()
	adminRouter.ServeHTTP(recSession, httptest.NewRequest(http.MethodGet, "/api/v1/channels/"+string(chID)+"/sessions/sess_123", nil))
	if recSession.Code != http.StatusOK {
		t.Fatalf("session get status = %d body = %s", recSession.Code, recSession.Body.String())
	}

	recBad := httptest.NewRecorder()
	adminRouter.ServeHTTP(recBad, httptest.NewRequest(http.MethodGet, "/api/v1/channels/"+string(chID)+"/sessions/search?limit=101", nil))
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("limit=101 status = %d, want 400", recBad.Code)
	}

	deniedRouter := buildRouter(&auth.Principal{Kind: auth.APIKey, Subject: "key_1", APIKeyID: "key_1", AllChannels: false})
	recDenied := httptest.NewRecorder()
	deniedRouter.ServeHTTP(recDenied, httptest.NewRequest(http.MethodGet, "/api/v1/channels/"+string(chID)+"/sessions/search?q=test", nil))
	if recDenied.Code != http.StatusForbidden {
		t.Fatalf("unauthorized status = %d, want 403", recDenied.Code)
	}
}
