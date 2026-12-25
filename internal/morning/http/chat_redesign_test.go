package http

import (
	"context"
	"encoding/json/v2"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

type chatRedesignFixture struct {
	ChatService
	gotPermMode    string
	gotBotID       string
	gotGeneral     bool
	listCalls      int
	shrinkMode     bool
	resumedEntryID base.AgentEntryID
}

func (f *chatRedesignFixture) Start(_ context.Context, _ string, ref model.SessionRef, _ model.OutboxContentItem, _ func(model.ChatEvent), opts ...model.ChatStartOption) (model.ChatExecution, error) {
	var o model.ChatStartOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	f.gotPermMode = o.PermissionMode
	return model.ChatExecution{
		AgentSessionID: "as_test",
		InputEntryID:   "ae_test",
		SessionID:      ref.SessionID,
		InputMessageID: "msg_test",
	}, nil
}

func (f *chatRedesignFixture) ListSessions(_ context.Context, _, _, _, botID string, generalOnly bool, limit int) (model.ChatSessionPage, error) {
	f.listCalls++
	f.gotBotID = botID
	f.gotGeneral = generalOnly
	content := "ok"
	count := 1
	if f.shrinkMode && limit > 1 {
		content = strings.Repeat("x", 2<<20)
		count = 2
	}
	payload, _ := sqltype.EncodeJSON(map[string]any{
		"suggestion": map[string]any{"text": "Ask follow-up", "messageID": "msg_1"},
	})
	items := make([]model.ChatSession, 0, count)
	for i := range count {
		items = append(items, model.ChatSession{
			ID:      "sess_" + string(rune('a'+i)),
			BotID:   botID,
			Name:    "Session",
			Content: content,
			Payload: payload,
		})
	}
	return model.ChatSessionPage{Items: items}, nil
}

func (f *chatRedesignFixture) ResumeApproval(_ context.Context, _, sessionID string, entryID base.AgentEntryID) (model.ChatApproval, error) {
	f.resumedEntryID = entryID
	return model.ChatApproval{
		ID:        entryID,
		SessionID: sessionID,
		MessageID: "msg_1",
		ToolID:    "channel.ch_1.react",
		ToolTitle: "React",
		Status:    "answered",
	}, nil
}

func TestChatSendPermissionModeAndSessionFiltersAndResumeApproval(t *testing.T) {
	t.Parallel()
	f := &chatRedesignFixture{}
	s := &Service{chat: f}
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin}))
		c.Next()
	})
	r.POST("/messages", s.handleChatSend)
	r.GET("/sessions", s.handleChatSessions)
	r.POST("/sessions/:sessionID/approvals/:entryID/resume", s.handleResumeChatApproval)

	req := httptest.NewRequest("POST", "/messages", strings.NewReader(`{"sessionID":"s1","permissionMode":"read_only","contents":[{"type":"text","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 200 || f.gotPermMode != "read_only" {
		t.Fatalf("valid permissionMode: code=%d perm=%q body=%s", w.Code, f.gotPermMode, w.Body)
	}

	f.gotPermMode = "stale"
	req = httptest.NewRequest("POST", "/messages", strings.NewReader(`{"sessionID":"s1","contents":[{"type":"text","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 200 || f.gotPermMode != "" {
		t.Fatalf("omitted permissionMode: code=%d perm=%q", w.Code, f.gotPermMode)
	}

	req = httptest.NewRequest("POST", "/messages", strings.NewReader(`{"sessionID":"s1","permissionMode":"god_mode","contents":[{"type":"text","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 400 {
		t.Fatalf("invalid permissionMode: code=%d want=400 body=%s", w.Code, w.Body)
	}

	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/sessions?botID=bot_1&general=true", nil))
	if w.Code != 400 {
		t.Fatalf("botID+general=true: code=%d want=400 body=%s", w.Code, w.Body)
	}

	f.shrinkMode = true
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/sessions?botID=bot_1&limit=2", nil))
	if w.Code != 200 || f.listCalls != 2 || f.gotBotID != "bot_1" || f.gotGeneral {
		t.Fatalf("shrink retry with botID: code=%d calls=%d botID=%q general=%v body=%s", w.Code, f.listCalls, f.gotBotID, f.gotGeneral, w.Body)
	}
	var sessResp struct {
		Data ChatSessionsResp `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &sessResp); err != nil {
		t.Fatal(err)
	}
	if len(sessResp.Data.Items) != 1 || sessResp.Data.Items[0].Suggestion == nil || sessResp.Data.Items[0].Suggestion.Text != "Ask follow-up" || sessResp.Data.Items[0].Suggestion.MessageID != "msg_1" {
		t.Fatalf("suggestion decoding failed: %+v", sessResp.Data.Items)
	}

	entryID := base.NewAgentEntryID()
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/sessions/s1/approvals/"+string(entryID)+"/resume", nil))
	if w.Code != 200 || f.resumedEntryID != entryID {
		t.Fatalf("resume approval: code=%d got=%q want=%q body=%s", w.Code, f.resumedEntryID, entryID, w.Body)
	}

	raw, err := json.Marshal(ChatStreamEvent{Type: "submessage.delta", MessageID: "m1", SubmessageID: "s1", BlockType: "reasoning", Delta: "abc"})
	if err != nil || !strings.Contains(string(raw), `"blockType":"reasoning"`) {
		t.Fatalf("ChatStreamEvent blockType: %s err=%v", raw, err)
	}
}
