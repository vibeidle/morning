package model

import (
	"encoding/json/v2"
	"slices"
	"unicode/utf8"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// QuestionInput is a bounded questionnaire; IDs, rather than labels, identify choices.
type QuestionInput struct {
	Questions []Question `json:"questions"`
}

// Question is one single, multi, text or secret prompt.
type Question struct {
	ID       string           `json:"id"`
	Header   string           `json:"header"`
	Question string           `json:"question"`
	Type     string           `json:"type"`
	Options  []QuestionOption `json:"options,omitempty"`
	// Target is where a secret answer is stored; the plaintext never enters the conversation.
	Target *QuestionTarget `json:"target,omitempty"`
}

// QuestionTargetProviderKey stores a secret answer as a model provider's API key.
const QuestionTargetProviderKey = "modelProviderAPIKey"

// QuestionSecretStored is the only model-visible answer to a secret question.
const QuestionSecretStored = "stored"

// QuestionTarget names the storage a secret answer is written to.
type QuestionTarget struct {
	Kind       string `json:"kind"`
	ProviderID string `json:"providerID"`
}

// QuestionOption is a model-authored choice with stable identity.
type QuestionOption struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description"`
}

// QuestionAnswer preserves exact user text and selected option IDs; a secret answer keeps only Secret = "stored".
type QuestionAnswer struct {
	QuestionID string   `json:"questionID"`
	OptionIDs  []string `json:"optionIDs"`
	Text       string   `json:"text"`
	Secret     string   `json:"secret,omitempty"`
}

// QuestionResult is the sole model-visible terminal result for a questionnaire.
type QuestionResult struct {
	Status  string           `json:"status"`
	Answers []QuestionAnswer `json:"answers,omitempty"`
}

// ChatQuestion projects the durable call and its answer without exposing a principal identifier.
type ChatQuestion struct {
	ID          base.AgentEntryID `json:"id"`
	SessionID   string            `json:"sessionID"`
	MessageID   string            `json:"messageID"`
	Questions   []Question        `json:"questions"`
	Status      string            `json:"status"`
	CanAnswer   bool              `json:"canAnswer"`
	Answers     []QuestionAnswer  `json:"answers,omitempty"`
	CanResume   bool              `json:"canResume"`
	ResumeError string            `json:"resumeError,omitempty"`
}

// Validate rejects malformed or oversized input without truncation.
func (in QuestionInput) Validate() error {
	if len(in.Questions) < 1 || len(in.Questions) > 3 {
		return errors.ErrInvalidArgument.New("Provide 1 to 3 questions")
	}
	ids := map[string]bool{}
	for _, q := range in.Questions {
		if !base.ValidKey(q.ID) || ids[q.ID] || !boundedText(q.Header, 1, 12) || !boundedText(q.Question, 1, 1000) {
			return errors.ErrInvalidArgument.New("Invalid question identity or text")
		}
		ids[q.ID] = true
		if q.Type == "secret" {
			if len(q.Options) != 0 || q.Target == nil || q.Target.Kind != QuestionTargetProviderKey || !base.ValidKey(q.Target.ProviderID) {
				return errors.ErrInvalidArgument.New("Secret questions have no options and need target {kind: modelProviderAPIKey, providerID}")
			}
			continue
		}
		if q.Target != nil {
			return errors.ErrInvalidArgument.New("Only secret questions have a target")
		}
		if q.Type == "text" {
			if len(q.Options) != 0 {
				return errors.ErrInvalidArgument.New("Text questions have no options")
			}
			continue
		}
		if (q.Type != "single" && q.Type != "multi") || len(q.Options) < 2 || len(q.Options) > 4 {
			return errors.ErrInvalidArgument.New("Choice questions require 2 to 4 options")
		}
		opts := map[string]bool{}
		for _, o := range q.Options {
			if !base.ValidKey(o.ID) || opts[o.ID] || !boundedText(o.Label, 1, 80) || !boundedText(o.Description, 0, 240) {
				return errors.ErrInvalidArgument.New("Invalid option identity or text")
			}
			opts[o.ID] = true
		}
	}
	return nil
}

// ValidateAnswers checks the complete batch and canonicalizes selection order for idempotent receipts.
func (in QuestionInput) ValidateAnswers(answers []QuestionAnswer) ([]QuestionAnswer, error) {
	raw, err := json.Marshal(answers)
	if err != nil {
		return nil, err
	}
	if len(raw) > 32<<10 || len(answers) != len(in.Questions) {
		return nil, errors.ErrInvalidArgument.New("Answer every question within 32 KiB")
	}
	out := make([]QuestionAnswer, 0, len(answers))
	seen := map[string]bool{}
	for _, q := range in.Questions {
		i := slices.IndexFunc(answers, func(a QuestionAnswer) bool { return a.QuestionID == q.ID })
		if i < 0 || seen[answers[i].QuestionID] {
			return nil, errors.ErrInvalidArgument.New("Unknown or repeated question ID")
		}
		a := answers[i]
		seen[a.QuestionID] = true
		if a.Secret != "" || !boundedText(a.Text, 0, 4000) || (q.Type == "text" || q.Type == "secret") && (len(a.OptionIDs) > 0 || a.Text == "") || q.Type == "single" && len(a.OptionIDs) > 1 || q.Type != "text" && len(a.OptionIDs) == 0 && a.Text == "" {
			return nil, errors.ErrInvalidArgument.New("Invalid answer text or selection")
		}
		selected := map[string]bool{}
		for _, id := range a.OptionIDs {
			if selected[id] || !slices.ContainsFunc(q.Options, func(o QuestionOption) bool { return o.ID == id }) {
				return nil, errors.ErrInvalidArgument.New("Unknown or repeated option ID")
			}
			selected[id] = true
		}
		a.OptionIDs = slices.Clone(a.OptionIDs)
		slices.Sort(a.OptionIDs)
		out = append(out, a)
	}
	return out, nil
}
func boundedText(s string, min, max int) bool {
	n := utf8.RuneCountInString(s)
	return utf8.ValidString(s) && n >= min && n <= max
}

// QuestionSchema is structural to keep the frozen first-turn wire within 1,700 bytes; Validate owns every limit and identity rule.
const QuestionSchema = `{"type":"object","required":["questions"],"properties":{"questions":{"type":"array","items":{"required":["id","header","question","type"],"properties":{"id":{},"header":{},"question":{},"type":{"enum":["single","multi","text","secret"]},"options":{"type":"array","items":{"required":["id","label"],"properties":{"id":{},"label":{},"description":{}}}},"target":{"properties":{"kind":{"const":"modelProviderAPIKey"},"providerID":{}}}}}}}}`
