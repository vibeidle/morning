package http

import (
	"context"
	"encoding/json/v2"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

// The fixture deliberately exceeds the public envelope budget, as a content provider can after DTO expansion.
type chatBudgetFixture struct{ ChatService }

func (chatBudgetFixture) ListSessions(_ context.Context, _, _, _, _ string, _ bool, limit int) (model.ChatSessionPage, error) {
	ids := []string{"first", "last"}
	if limit == 1 {
		ids = ids[:1]
	}
	page := model.ChatSessionPage{Pagination: base.Pagination{HasMoreAfter: limit == 1, AfterCursor: ids[len(ids)-1]}}
	for _, id := range ids {
		page.Items = append(page.Items, model.ChatSession{ID: id, Content: strings.Repeat("x", 2<<20)})
	}
	return page, nil
}
func (chatBudgetFixture) Messages(_ context.Context, q model.MessageQuery) (model.ChatMessagePage, error) {
	ids := []string{"first", "last"}
	if q.Limit == 1 {
		ids = ids[1:]
	}
	page := model.ChatMessagePage{Pagination: base.Pagination{HasMoreBefore: q.Limit == 1, BeforeCursor: ids[0]}}
	for _, id := range ids {
		page.Items = append(page.Items, model.ChatMessage{ID: id, SessionID: q.SessionID, Type: "text", Content: strings.Repeat("x", 2<<20)})
	}
	return page, nil
}
func (chatBudgetFixture) Submessages(_ context.Context, q model.SubmessageQuery) (model.SubmessagePage, error) {
	ids := []string{"first", "last"}
	if q.Limit == 1 {
		ids = ids[:1]
	}
	page := model.SubmessagePage{Pagination: base.Pagination{HasMoreAfter: q.Limit == 1, AfterCursor: ids[len(ids)-1]}}
	for _, id := range ids {
		page.Items = append(page.Items, model.Submessage{ID: id, SessionID: q.SessionID, MessageID: q.MessageID, Type: "text", Content: strings.Repeat("x", 2<<20)})
	}
	return page, nil
}

func TestChatPublicPageBudget(t *testing.T) {
	t.Parallel()
	s := &Service{chat: chatBudgetFixture{}}
	for _, tt := range []struct {
		name           string
		handler        gin.HandlerFunc
		wantID, cursor string
	}{
		{"sessions", s.handleChatSessions, "first", "after_cursor"},
		{"messages", s.handleChatMessages, "last", "before_cursor"},
		{"submessages", s.handleChatSubmessages, "first", "after_cursor"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest("GET", "/?limit=2", nil)
			c.Params = gin.Params{{Key: "sessionID", Value: "session"}, {Key: "messageID", Value: "message"}}
			tt.handler(c)
			if recorder.Code != 200 || recorder.Body.Len() > model.MaxResponseBytes {
				t.Fatalf("response status=%d size=%d", recorder.Code, recorder.Body.Len())
			}
			var response struct {
				Data struct {
					Items []struct {
						ID string `json:"id"`
					} `json:"items"`
					Pagination map[string]any `json:"pagination"`
				} `json:"data"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if len(response.Data.Items) != 1 || response.Data.Items[0].ID != tt.wantID || response.Data.Pagination[tt.cursor] != tt.wantID {
				t.Fatalf("page lost direction or continuation: count=%d pagination=%v", len(response.Data.Items), response.Data.Pagination)
			}
		})
	}
}
