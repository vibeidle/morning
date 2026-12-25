package http

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

type questionHTTPFixture struct {
	ChatService
	subject, session string
	id               base.AgentEntryID
	answers          []model.QuestionAnswer
	calls            int
}

func (f *questionHTTPFixture) Answer(_ context.Context, subject, session string, id base.AgentEntryID, answers []model.QuestionAnswer) (model.ChatQuestion, error) {
	f.subject, f.session, f.id, f.answers = subject, session, id, answers
	f.calls++
	if answers[0].QuestionID == "key" {
		secret := model.Question{ID: "key", Header: "API key", Question: "Paste the key", Type: "secret", Target: &model.QuestionTarget{Kind: model.QuestionTargetProviderKey, ProviderID: "p1"}}
		return model.ChatQuestion{ID: id, SessionID: session, Status: "answered", Questions: []model.Question{secret}, Answers: []model.QuestionAnswer{{QuestionID: "key", OptionIDs: []string{}, Secret: model.QuestionSecretStored}}}, nil
	}
	return model.ChatQuestion{ID: id, SessionID: session, Status: "answered", Questions: []model.Question{}, Answers: answers}, nil
}
func (f *questionHTTPFixture) CancelQuestion(_ context.Context, subject, session string, id base.AgentEntryID) (model.ChatQuestion, error) {
	f.subject, f.session, f.id = subject, session, id
	return model.ChatQuestion{ID: id, SessionID: session, Status: "superseded", Questions: []model.Question{}}, nil
}

func TestQuestionHTTPContracts(t *testing.T) {
	t.Parallel()
	fixture := &questionHTTPFixture{}
	s := &Service{chat: fixture}
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), &auth.Principal{Kind: auth.APIKey, Subject: "key-creator"}))
		c.Next()
	})
	router.POST("/sessions/:sessionID/questions/:questionID/answer", s.handleAnswerQuestion)
	router.POST("/sessions/:sessionID/cancel", s.handleChatCancel)
	submit := func(path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	q := base.NewAgentEntryID()
	path := "/sessions/session/questions/" + string(q) + "/answer"
	w := submit(path, `{"answers":[{"questionID":"q","optionIDs":["b"],"text":""}]}`)
	if w.Code != 200 || fixture.subject != "key-creator" || fixture.session != "session" || fixture.id != q || len(fixture.answers) != 1 || fixture.answers[0].OptionIDs[0] != "b" {
		t.Fatalf("answer HTTP: %d %s %+v", w.Code, w.Body.String(), fixture)
	}
	for _, body := range []string{`{"answers":[],"principal":"someone-else"}`, `{"answers":[{"questionID":"q","optionIDs":[],"text":"` + strings.Repeat("x", 32<<10) + `"}]}`} {
		if w := submit(path, body); w.Code != 400 {
			t.Fatalf("invalid body accepted: %d", w.Code)
		}
	}
	if fixture.calls != 1 {
		t.Fatal("invalid body reached domain")
	}
	if w := submit(path, `{"answers":[{"questionID":"key","optionIDs":[],"text":"x","secret":"stored"}]}`); w.Code != 400 || fixture.calls != 1 {
		t.Fatalf("client-set secret marker accepted: %d", w.Code)
	}
	w = submit(path, `{"answers":[{"questionID":"key","optionIDs":[],"text":"sk-plain-1"}]}`)
	if body := w.Body.String(); w.Code != 200 || fixture.answers[0].Text != "sk-plain-1" || strings.Contains(body, "sk-plain-1") || !strings.Contains(body, `"secret":"stored"`) || !strings.Contains(body, `"type":"secret"`) || !strings.Contains(body, `"target":{"kind":"modelProviderAPIKey","providerID":"p1"}`) {
		t.Fatalf("secret answer HTTP: %d %s", w.Code, body)
	}
	w = submit("/sessions/session/cancel?questionID="+string(q), "")
	if w.Code != 200 || fixture.id != q || !strings.Contains(w.Body.String(), `"status":"superseded"`) {
		t.Fatalf("targeted cancel: %d %s", w.Code, w.Body.String())
	}
}
