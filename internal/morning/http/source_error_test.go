package http

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type sourceHandlerChannels struct {
	ChannelService
	channel         model.Channel
	getSession      func(context.Context, base.ChannelID, string) (model.Session, error)
	listSessions    func(context.Context, base.ChannelID, string, string, string, int) (model.SessionPage, error)
	listMessages    func(context.Context, base.ChannelID, model.MessageQuery) (model.MessagePage, error)
	listSubmessages func(context.Context, base.ChannelID, model.SubmessageQuery) (model.SubmessagePage, error)
}

func (f *sourceHandlerChannels) GetChannel(context.Context, string) (model.Channel, error) {
	return f.channel, nil
}

func (f *sourceHandlerChannels) GetSession(ctx context.Context, id base.ChannelID, key string) (model.Session, error) {
	return f.getSession(ctx, id, key)
}

func (f *sourceHandlerChannels) ListSessions(ctx context.Context, id base.ChannelID, after, before, filter string, limit int) (model.SessionPage, error) {
	return f.listSessions(ctx, id, after, before, filter, limit)
}

func (f *sourceHandlerChannels) ListMessages(ctx context.Context, id base.ChannelID, q model.MessageQuery) (model.MessagePage, error) {
	return f.listMessages(ctx, id, q)
}

func (f *sourceHandlerChannels) ListSubmessages(ctx context.Context, id base.ChannelID, q model.SubmessageQuery) (model.SubmessagePage, error) {
	return f.listSubmessages(ctx, id, q)
}

type sourceFailure struct {
	err  error
	data map[string]any
}

func (e sourceFailure) Error() string        { return e.err.Error() }
func (e sourceFailure) Unwrap() error        { return e.err }
func (e sourceFailure) Data() map[string]any { return e.data }

func sourceRouter(s *Service) *gin.Engine {
	router := gin.New()
	router.Use(func(c *gin.Context) {
		if auth.FromContext(c.Request.Context()) == nil {
			c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin}))
		}
		c.Next()
	})
	router.GET("/api/v1/channels/:channelID/sessions", s.handleSessions)
	router.GET("/api/v1/channels/:channelID/sessions/:sessionID", s.handleSourceSession)
	router.GET("/api/v1/channels/:channelID/sessions/:sessionID/messages", s.handleMessages)
	router.GET("/api/v1/channels/:channelID/sessions/:sessionID/messages/:messageID/submessages", s.handleSubmessages)
	return router
}

func newSourceService(channels *sourceHandlerChannels) *Service {
	channels.channel = model.Channel{ID: base.NewChannelID(), ChannelType: "mock", AccountID: "handler"}
	return &Service{channels: channels}
}

func readEnvelope(t *testing.T, recorder *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(recorder.Body.String(), err)
	}
	return body
}

func TestSourceHandlersKeepSafeFailureData(t *testing.T) {
	t.Parallel()
	reason := sourceFailure{err: errors.ErrInvalidArgument, data: map[string]any{"reason": "query_budget_exceeded", "maxBytes": int64(16777216)}}
	tests := []struct {
		name string
		path string
		wire func(*sourceHandlerChannels, error)
	}{
		{"sessions", "/api/v1/channels/%s/sessions", func(c *sourceHandlerChannels, err error) {
			c.listSessions = func(context.Context, base.ChannelID, string, string, string, int) (model.SessionPage, error) {
				return model.SessionPage{}, err
			}
		}},
		{"session", "/api/v1/channels/%s/sessions/s", func(c *sourceHandlerChannels, err error) {
			c.getSession = func(context.Context, base.ChannelID, string) (model.Session, error) { return model.Session{}, err }
		}},
		{"messages", "/api/v1/channels/%s/sessions/s/messages", func(c *sourceHandlerChannels, err error) {
			c.listMessages = func(context.Context, base.ChannelID, model.MessageQuery) (model.MessagePage, error) {
				return model.MessagePage{}, err
			}
		}},
		{"submessages", "/api/v1/channels/%s/sessions/s/messages/m/submessages", func(c *sourceHandlerChannels, err error) {
			c.listSubmessages = func(context.Context, base.ChannelID, model.SubmessageQuery) (model.SubmessagePage, error) {
				return model.SubmessagePage{}, err
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			channels := &sourceHandlerChannels{}
			tc.wire(channels, reason)
			service := newSourceService(channels)
			recorder := httptest.NewRecorder()
			sourceRouter(service).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, strings.Replace(tc.path, "%s", string(channels.channel.ID), 1), nil))
			body := readEnvelope(t, recorder)
			data, _ := body["data"].(map[string]any)
			if recorder.Code != http.StatusBadRequest || data["reason"] != "query_budget_exceeded" || data["maxBytes"] != float64(16777216) {
				t.Fatalf("safe data = %d %s", recorder.Code, recorder.Body.String())
			}
			if strings.Contains(recorder.Body.String(), "secret") || strings.Contains(recorder.Body.String(), "debug") {
				t.Fatalf("unsafe data leaked: %s", recorder.Body.String())
			}
		})
	}
}

func TestSourceHandlersPaginationViolationIsBadGateway(t *testing.T) {
	t.Parallel()
	failure := func() error {
		return channelclient.InvalidPagination(errors.ErrUpstream.New("Channel returned invalid page metadata."))
	}
	for _, tc := range []struct {
		name   string
		path   string
		wire   func(*sourceHandlerChannels)
		status int
	}{
		{"sessions", "/api/v1/channels/%s/sessions", func(c *sourceHandlerChannels) {
			c.listSessions = func(context.Context, base.ChannelID, string, string, string, int) (model.SessionPage, error) {
				return model.SessionPage{}, failure()
			}
		}, http.StatusBadGateway},
		{"messages", "/api/v1/channels/%s/sessions/s/messages", func(c *sourceHandlerChannels) {
			c.listMessages = func(context.Context, base.ChannelID, model.MessageQuery) (model.MessagePage, error) {
				return model.MessagePage{}, failure()
			}
		}, http.StatusBadGateway},
		{"submessages", "/api/v1/channels/%s/sessions/s/messages/m/submessages", func(c *sourceHandlerChannels) {
			c.listSubmessages = func(context.Context, base.ChannelID, model.SubmessageQuery) (model.SubmessagePage, error) {
				return model.SubmessagePage{}, failure()
			}
		}, http.StatusBadGateway},
		{"invalid-user-cursor", "/api/v1/channels/%s/sessions?after=END", func(*sourceHandlerChannels) {}, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			channels := &sourceHandlerChannels{}
			tc.wire(channels)
			service := newSourceService(channels)
			recorder := httptest.NewRecorder()
			sourceRouter(service).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, strings.Replace(tc.path, "%s", string(channels.channel.ID), 1), nil))
			body := readEnvelope(t, recorder)
			if recorder.Code != tc.status {
				t.Fatalf("status = %d %s", recorder.Code, recorder.Body.String())
			}
			data, _ := body["data"].(map[string]any)
			if tc.status == http.StatusBadGateway && data["reason"] != "invalid_pagination" {
				t.Fatalf("reason = %v %s", data, recorder.Body.String())
			}
			if tc.status == http.StatusBadRequest && data != nil {
				t.Fatalf("invalid user input returned source data: %s", recorder.Body.String())
			}
		})
	}
}

func handlerMessage(channelID base.ChannelID, id, content string, at time.Time) model.Message {
	media, _ := sqltype.EncodeJSON([]base.Media{})
	mentions, _ := sqltype.EncodeJSON([]base.Mention{})
	return model.Message{ChannelID: channelID, SessionID: "s", ID: id, Type: "text", Content: content, Time: at, Media: media, Mentions: mentions}
}

func pagedMessageSource(channelID base.ChannelID, items []model.Message, queries *[]model.MessageQuery) func(context.Context, base.ChannelID, model.MessageQuery) (model.MessagePage, error) {
	return func(_ context.Context, _ base.ChannelID, q model.MessageQuery) (model.MessagePage, error) {
		*queries = append(*queries, q)
		limit := q.Limit
		if limit == 0 {
			limit = 100
		}
		selected := items
		reverse := q.Before != "" || q.After == "" && q.Start == ""
		page := model.MessagePage{Total: new(int64(len(items)))}
		if len(selected) > limit {
			if reverse {
				selected = selected[len(selected)-limit:]
				page.Pagination.HasMoreBefore, page.Pagination.BeforeCursor = true, selected[0].ID
			} else {
				selected = selected[:limit]
				page.Pagination.HasMoreAfter, page.Pagination.AfterCursor = true, selected[len(selected)-1].ID
			}
		}
		page.Items = selected
		return page, nil
	}
}

func TestR6PublicPageRefitsOnlyOverFourMiB(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	channelID := base.NewChannelID()
	for _, tc := range []struct {
		name        string
		contentSize int
		wantItems   int
		wantIDs     []string
		before      string
	}{
		{"transportable-soft-overflow", 980_000, 4, []string{"m0", "m1", "m2", "m3"}, ""},
		{"public-dto-overflow", 1_100_000, 3, []string{"m1", "m2", "m3"}, "m1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var items []model.Message
			for i := range 4 {
				items = append(items, handlerMessage(channelID, "m"+string(rune('0'+i)), strings.Repeat("a", tc.contentSize), at.Add(time.Duration(i)*time.Second)))
			}
			var queries []model.MessageQuery
			channels := &sourceHandlerChannels{listMessages: pagedMessageSource(channelID, items, &queries)}
			service := newSourceService(channels)
			recorder := httptest.NewRecorder()
			sourceRouter(service).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/channels/"+string(channelID)+"/sessions/s/messages?limit=10", nil))
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d %s", recorder.Code, recorder.Body.String())
			}
			var body struct {
				Data MessagesResp `json:"data"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || len(body.Data.Items) != tc.wantItems {
				t.Fatalf("items = %d err=%v", len(body.Data.Items), err)
			}
			if recorder.Body.Len() > 4<<20 {
				t.Fatalf("public response exceeds 4 MiB: %d", recorder.Body.Len())
			}
			for i, want := range tc.wantIDs {
				if body.Data.Items[i].ID != want {
					t.Fatalf("item %d ID = %q, want %q", i, body.Data.Items[i].ID, want)
				}
			}
			pagination := body.Data.Pagination
			if pagination.HasMoreAfter || pagination.AfterCursor != nil || pagination.HasMoreBefore != (tc.before != "") {
				t.Fatalf("refitted pagination = %+v", pagination)
			}
			if tc.before == "" && pagination.BeforeCursor != nil || tc.before != "" && (pagination.BeforeCursor == nil || *pagination.BeforeCursor != tc.before) {
				t.Fatalf("refitted before cursor = %v, want %q", pagination.BeforeCursor, tc.before)
			}
			for _, query := range queries {
				if query.SessionID != "s" || query.After != "" || query.Before != "" || query.Start != "" {
					t.Fatalf("source query scope changed: %+v", query)
				}
			}
		})
	}
}

func TestSourceSubmessageRefitFailureKeepsSafeData(t *testing.T) {
	t.Parallel()
	channelID := base.NewChannelID()
	media, _ := sqltype.EncodeJSON([]base.Media{})
	mentions, _ := sqltype.EncodeJSON([]base.Mention{})
	items := []model.Submessage{
		{ID: "a", Position: 0, Type: "text", Content: strings.Repeat("a", 2<<20), Media: media, Mentions: mentions},
		{ID: "b", Position: 1, Type: "text", Content: strings.Repeat("b", 2<<20), Media: media, Mentions: mentions},
	}
	calls := 0
	channels := &sourceHandlerChannels{listSubmessages: func(context.Context, base.ChannelID, model.SubmessageQuery) (model.SubmessagePage, error) {
		calls++
		if calls == 1 {
			return model.SubmessagePage{Items: items}, nil
		}
		return model.SubmessagePage{}, sourceFailure{err: errors.ErrUpstream, data: map[string]any{"reason": "record_too_large"}}
	}}
	service := newSourceService(channels)
	recorder := httptest.NewRecorder()
	path := "/api/v1/channels/" + string(channelID) + "/sessions/s/messages/m/submessages?limit=10"
	sourceRouter(service).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
	body := readEnvelope(t, recorder)
	data, _ := body["data"].(map[string]any)
	if recorder.Code != http.StatusBadGateway || data["reason"] != "record_too_large" {
		t.Fatalf("refit failure = %d %s", recorder.Code, recorder.Body.String())
	}
}

func TestSourceSessionHandlersKeepRecordTooLargeReason(t *testing.T) {
	t.Parallel()
	failure := sourceFailure{err: errors.ErrUpstream, data: map[string]any{"reason": "record_too_large"}}
	for _, tc := range []struct {
		name string
		path string
		wire func(*sourceHandlerChannels)
	}{
		{"sessions", "/api/v1/channels/%s/sessions", func(c *sourceHandlerChannels) {
			c.listSessions = func(context.Context, base.ChannelID, string, string, string, int) (model.SessionPage, error) {
				return model.SessionPage{}, failure
			}
		}},
		{"session", "/api/v1/channels/%s/sessions/s", func(c *sourceHandlerChannels) {
			c.getSession = func(context.Context, base.ChannelID, string) (model.Session, error) {
				return model.Session{}, failure
			}
		}},
		{"submessages", "/api/v1/channels/%s/sessions/s/messages/m/submessages", func(c *sourceHandlerChannels) {
			c.listSubmessages = func(context.Context, base.ChannelID, model.SubmessageQuery) (model.SubmessagePage, error) {
				return model.SubmessagePage{}, failure
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			channels := &sourceHandlerChannels{}
			tc.wire(channels)
			service := newSourceService(channels)
			recorder := httptest.NewRecorder()
			sourceRouter(service).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, strings.Replace(tc.path, "%s", string(channels.channel.ID), 1), nil))
			body := readEnvelope(t, recorder)
			data, _ := body["data"].(map[string]any)
			if recorder.Code != http.StatusBadGateway || data["reason"] != "record_too_large" {
				t.Fatalf("record_too_large = %d %s", recorder.Code, recorder.Body.String())
			}
		})
	}
}
