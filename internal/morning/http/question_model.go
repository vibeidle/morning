package http

import "github.com/vibeidle/morning/internal/morning/model"

// QuestionResp contains one bounded prompt and its stable choice IDs.
type QuestionResp struct {
	ID       string               `json:"id" binding:"required"`
	Header   string               `json:"header" binding:"required" maxLength:"12"`
	Question string               `json:"question" binding:"required" maxLength:"1000"`
	Type     string               `json:"type" binding:"required" enums:"single,multi,text,secret"`
	Options  []QuestionOptionResp `json:"options,omitempty"`
	// Target is where a secret answer is saved; the answer itself never returns.
	Target *QuestionTargetResp `json:"target,omitempty"`
}

// QuestionTargetResp names the configuration a secret answer is written to.
type QuestionTargetResp struct {
	Kind       string `json:"kind" binding:"required" enums:"modelProviderAPIKey"`
	ProviderID string `json:"providerID" binding:"required"`
}

// QuestionOptionResp is a selectable value identified independently of its label.
type QuestionOptionResp struct {
	ID          string `json:"id" binding:"required"`
	Label       string `json:"label" binding:"required" maxLength:"80"`
	Description string `json:"description" binding:"required" maxLength:"240"`
}

// QuestionAnswerValue is a complete answer identified by question and option IDs; Text carries a text or secret answer.
type QuestionAnswerValue struct {
	QuestionID string   `json:"questionID" binding:"required"`
	OptionIDs  []string `json:"optionIDs" binding:"required"`
	Text       string   `json:"text" binding:"required" maxLength:"4000"`
}

// QuestionAnswerResp is a saved answer; a secret answer keeps only the stored marker, never its text.
type QuestionAnswerResp struct {
	QuestionID string   `json:"questionID" binding:"required"`
	OptionIDs  []string `json:"optionIDs" binding:"required"`
	Text       string   `json:"text" binding:"required" maxLength:"4000"`
	Secret     string   `json:"secret,omitempty" enums:"stored"`
}

// AnswerQuestionReq submits the complete questionnaire; at most 32 KiB including JSON encoding.
type AnswerQuestionReq struct {
	Answers []QuestionAnswerValue `json:"answers" binding:"required" minItems:"1" maxItems:"3"`
}

// ChatQuestionResp is a durable question receipt; only the original currently authorized principal can answer.
type ChatQuestionResp struct {
	ID          string               `json:"id" binding:"required"`
	SessionID   string               `json:"sessionID" binding:"required"`
	MessageID   string               `json:"messageID" binding:"required"`
	Questions   []QuestionResp       `json:"questions" binding:"required"`
	Status      string               `json:"status" binding:"required" enums:"pending,answered,canceled,superseded,expired"`
	CanAnswer   bool                 `json:"canAnswer" binding:"required"`
	Answers     []QuestionAnswerResp `json:"answers,omitempty"`
	CanResume   bool                 `json:"canResume" binding:"required"`
	ResumeError string               `json:"resumeError,omitempty"`
}

// ChatQuestionsResp lists saved questionnaire receipts in conversation order.
type ChatQuestionsResp struct {
	Items []ChatQuestionResp `json:"items" binding:"required"`
}

func chatQuestionResp(q model.ChatQuestion) ChatQuestionResp {
	out := ChatQuestionResp{ID: string(q.ID), SessionID: q.SessionID, MessageID: q.MessageID, Status: q.Status, CanAnswer: q.CanAnswer, CanResume: q.CanResume, ResumeError: q.ResumeError, Questions: []QuestionResp{}}
	for _, v := range q.Questions {
		item := QuestionResp{ID: v.ID, Header: v.Header, Question: v.Question, Type: v.Type}
		if v.Target != nil {
			item.Target = &QuestionTargetResp{Kind: v.Target.Kind, ProviderID: v.Target.ProviderID}
		}
		for _, o := range v.Options {
			item.Options = append(item.Options, QuestionOptionResp{ID: o.ID, Label: o.Label, Description: o.Description})
		}
		out.Questions = append(out.Questions, item)
	}
	for _, a := range q.Answers {
		out.Answers = append(out.Answers, QuestionAnswerResp{QuestionID: a.QuestionID, OptionIDs: a.OptionIDs, Text: a.Text, Secret: a.Secret})
	}
	return out
}

// ChatCancelResp reports cancellation and, for an explicit question ID, its durable terminal receipt.
type ChatCancelResp struct {
	Canceled bool              `json:"canceled" binding:"required"`
	Question *ChatQuestionResp `json:"question,omitempty"`
}
