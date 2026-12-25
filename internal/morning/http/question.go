package http

import (
	"net/http"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

// handleChatQuestions reads durable questionnaires.
//
//	@Summary		List chat questions
//	@Description	Administrator only. Revalidate current access; canAnswer is true only for the original caller while pending. Returns durable pending and terminal cards in conversation order, including any saved-answer resume failure. No automatic expiry.
//	@ID				listChatQuestions
//	@Tags			Morning chat
//	@Produce		json
//	@Param			sessionID	path		string	true	"Chat session ID"
//	@Success		200			{object}	SuccessResp[ChatQuestionsResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid session"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Administrator required"
//	@Failure		404			{object}	basehttp.Response	"Session not found"
//	@Failure		default		{object}	basehttp.Response	"Read failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/chat/sessions/{sessionID}/questions [get]
func (s *Service) handleChatQuestions(c *gin.Context) {
	u, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	id, ok := sourceKey(c, "sessionID")
	if !ok {
		return
	}
	rows, err := s.chat.Questions(c.Request.Context(), u.Subject, id)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	out := ChatQuestionsResp{Items: []ChatQuestionResp{}}
	for _, q := range rows {
		out.Items = append(out.Items, chatQuestionResp(q))
	}
	basehttp.Success(c, out)
}

// handleAnswerQuestion accepts one answer batch.
//
//	@Summary		Answer a chat question
//	@Description	Only the original currently authorized principal may submit. Accept the complete answer batch by question/option IDs; text is at most 4000 characters per answer and the entire JSON body is at most 32 KiB. Atomically save one tool result and reserve one resume input. Concurrent or repeated submissions return the existing terminal receipt without another result or wake-up. A resume failure returns the saved answer with resumeError; repair configuration then use the resume endpoint.
//	@ID				answerChatQuestion
//	@Tags			Morning chat
//	@Accept			json
//	@Produce		json
//	@Param			sessionID	path		string				true	"Chat session ID"
//	@Param			questionID	path		string				true	"Question entry ID"
//	@Param			body		body		AnswerQuestionReq	true	"Complete answers, no unknown fields"
//	@Success		200			{object}	SuccessResp[ChatQuestionResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid answer or oversized body"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Original caller required"
//	@Failure		404			{object}	basehttp.Response	"Question not found in session"
//	@Failure		409			{object}	basehttp.Response	"Question is still being saved"
//	@Failure		default		{object}	basehttp.Response	"Save failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/chat/sessions/{sessionID}/questions/{questionID}/answer [post]
func (s *Service) handleAnswerQuestion(c *gin.Context) {
	u, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	sessionID, ok := sourceKey(c, "sessionID")
	if !ok {
		return
	}
	id, ok := sourceKey(c, "questionID")
	if !ok {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 32<<10)
	var in AnswerQuestionReq
	if !readJSON(c, &in) {
		return
	}
	answers := make([]model.QuestionAnswer, 0, len(in.Answers))
	for _, a := range in.Answers {
		answers = append(answers, model.QuestionAnswer{QuestionID: a.QuestionID, OptionIDs: a.OptionIDs, Text: a.Text})
	}
	q, err := s.chat.Answer(c.Request.Context(), u.Subject, sessionID, base.AgentEntryID(id), answers)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, chatQuestionResp(q))
}

// handleResumeQuestion admits a saved answer after a configuration failure.
//
//	@Summary		Resume an answered chat question
//	@Description	Only the original currently authorized principal may resume. Use current Chat configuration and the existing reserved input; never write another answer or replay completed tools. Repeated admission returns the existing receipt. Pending and other terminal states remain unchanged.
//	@ID				resumeChatQuestion
//	@Tags			Morning chat
//	@Produce		json
//	@Param			sessionID	path		string	true	"Chat session ID"
//	@Param			questionID	path		string	true	"Question entry ID"
//	@Success		200			{object}	SuccessResp[ChatQuestionResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid identity"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Original caller required"
//	@Failure		404			{object}	basehttp.Response	"Question not found"
//	@Failure		default		{object}	basehttp.Response	"Resume failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/chat/sessions/{sessionID}/questions/{questionID}/resume [post]
func (s *Service) handleResumeQuestion(c *gin.Context) {
	u, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	sessionID, ok := sourceKey(c, "sessionID")
	if !ok {
		return
	}
	id, ok := sourceKey(c, "questionID")
	if !ok {
		return
	}
	q, err := s.chat.ResumeQuestion(c.Request.Context(), u.Subject, sessionID, base.AgentEntryID(id))
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, chatQuestionResp(q))
}
