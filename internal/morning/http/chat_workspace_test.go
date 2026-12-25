package http

import (
	"context"
	"encoding/json/v2"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/model"
)

type chatWorkspaceHTTP struct {
	ChatService
	calls            int
	deleteCalls      int
	subject, session string
	keyword          string
	update           model.ChatSessionUpdate
	running          bool
}

func (f *chatWorkspaceHTTP) CreateSession(_ context.Context, subject, name string, opts ...model.ChatSessionUpdate) (model.ChatSession, error) {
	f.calls++
	f.subject = subject
	s := model.ChatSession{ID: "created-1", Name: name, Running: f.running}
	for _, opt := range opts {
		if opt.ModelID != nil {
			s.ModelID = *opt.ModelID
		}
		if opt.Reasoning != nil {
			s.Reasoning = *opt.Reasoning
		}
		if opt.FastMode != nil {
			s.FastMode = *opt.FastMode
		}
	}
	return s, nil
}

func (f *chatWorkspaceHTTP) UpdateSession(_ context.Context, subject, session string, update model.ChatSessionUpdate) (model.ChatSession, error) {
	f.calls++
	f.subject, f.session, f.update = subject, session, update
	out := model.ChatSession{ID: session, Running: f.running}
	if update.Name != nil {
		out.Name = *update.Name
	}
	if update.ModelID != nil {
		out.ModelID = *update.ModelID
	}
	if update.Reasoning != nil {
		out.Reasoning = *update.Reasoning
	}
	if update.FastMode != nil {
		out.FastMode = *update.FastMode
	}
	return out, nil
}

func (f *chatWorkspaceHTTP) DeleteSession(_ context.Context, subject, session string) error {
	f.deleteCalls++
	f.subject, f.session = subject, session
	return nil
}

func (f *chatWorkspaceHTTP) ListSessions(_ context.Context, _, _, keyword, _ string, _ bool, _ int) (model.ChatSessionPage, error) {
	f.keyword = keyword
	return model.ChatSessionPage{Items: []model.ChatSession{{ID: "s1", Name: "Weekly Sync", Running: f.running}}}, nil
}

func (f *chatWorkspaceHTTP) Session(_ context.Context, id string) (model.ChatSession, error) {
	return model.ChatSession{ID: id, Name: "Weekly Sync", Running: f.running}, nil
}

func TestChatWorkspaceHTTPPreferenceOnly(t *testing.T) {
	t.Parallel()
	f := &chatWorkspaceHTTP{running: true}
	s := &Service{chat: f}
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), &auth.Principal{Kind: auth.APIKey, Subject: "original-admin"}))
		c.Next()
	})
	r.GET("/sessions", s.handleChatSessions)
	r.POST("/sessions", s.handleCreateChatSession)
	r.GET("/sessions/:sessionID", s.handleChatSession)
	r.PUT("/sessions/:sessionID", s.handleUpdateChatSession)
	r.DELETE("/sessions/:sessionID", s.handleDeleteChatSession)
	put := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("PUT", "/sessions/management-chat", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	for _, body := range []string{`{"name":null}`, `{"modelID":null}`, `{"reasoning":null}`, `{"fastMode":null}`, `{"workingDirectory":null}`, `{"workingDirectory":{"path":"/topic/presale"}}`, `{"useTopicREADME":null}`, `{"principal":"someone-else"}`, `{"name":"a"} {}`} {
		if got := put(body); got.Code != 400 {
			t.Fatalf("accepted invalid session update: %s: %d %s", body, got.Code, got.Body)
		}
	}
	if f.calls != 0 {
		t.Fatal("invalid input reached session update service")
	}
	if got := put(`{"name":"Q4 Plan","modelID":"openai/gpt-6-sol","reasoning":"xhigh","fastMode":true}`); got.Code != 200 || f.subject != "original-admin" || f.session != "management-chat" || f.update.Name == nil || *f.update.Name != "Q4 Plan" || f.update.ModelID == nil || *f.update.ModelID != "openai/gpt-6-sol" || f.update.Reasoning == nil || *f.update.Reasoning != "xhigh" || f.update.FastMode == nil || !*f.update.FastMode {
		t.Fatalf("update session: %d %s %+v", got.Code, got.Body, f)
	}
	var putResp struct {
		Data ChatSessionResp `json:"data"`
	}
	if err := json.Unmarshal(put(`{"modelID":"o3","reasoning":"max","fastMode":false}`).Body.Bytes(), &putResp); err != nil || putResp.Data.ModelID != "o3" || putResp.Data.Reasoning != "max" || putResp.Data.FastMode {
		t.Fatalf("put response = %+v err=%v", putResp, err)
	}

	createReq := httptest.NewRequest("POST", "/sessions", strings.NewReader(`{"name":"Fast Chat","modelID":"gpt-6-sol","reasoning":"minimal","fastMode":true}`))
	createReq.Header.Set("Content-Type", "application/json")
	createRec := httptest.NewRecorder()
	r.ServeHTTP(createRec, createReq)
	var createResp struct {
		Data ChatSessionResp `json:"data"`
	}
	if createRec.Code != 200 || json.Unmarshal(createRec.Body.Bytes(), &createResp) != nil || createResp.Data.ModelID != "gpt-6-sol" || createResp.Data.Reasoning != "minimal" || !createResp.Data.FastMode {
		t.Fatalf("create session = %d %s", createRec.Code, createRec.Body)
	}

	listReq := httptest.NewRequest("GET", "/sessions?keyword=weekly", nil)
	listRec := httptest.NewRecorder()
	r.ServeHTTP(listRec, listReq)
	if listRec.Code != 200 || f.keyword != "weekly" {
		t.Fatalf("list with keyword: %d %s keyword=%q", listRec.Code, listRec.Body, f.keyword)
	}
	var listResp struct {
		Data ChatSessionsResp `json:"data"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil || len(listResp.Data.Items) != 1 || !listResp.Data.Items[0].Running {
		t.Fatalf("list running = %+v %v", listResp, err)
	}

	getReq := httptest.NewRequest("GET", "/sessions/management-chat", nil)
	getRec := httptest.NewRecorder()
	r.ServeHTTP(getRec, getReq)
	var getResp struct {
		Data ChatSessionResp `json:"data"`
	}
	if err := json.Unmarshal(getRec.Body.Bytes(), &getResp); err != nil || !getResp.Data.Running {
		t.Fatalf("get running = %+v %v", getResp, err)
	}

	delReq := httptest.NewRequest("DELETE", "/sessions/management-chat", nil)
	delRec := httptest.NewRecorder()
	r.ServeHTTP(delRec, delReq)
	if delRec.Code != 200 || f.deleteCalls != 1 || f.session != "management-chat" {
		t.Fatalf("delete: %d %s calls=%d", delRec.Code, delRec.Body, f.deleteCalls)
	}
}
